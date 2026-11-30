// Package discord holds the Discord webhook message types and a small
// client that posts them with rate-limit and retry handling.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Discord API limits, see https://discord.com/developers/docs/resources/message#embed-object-embed-limits.
const (
	MaxTitle         = 256
	MaxDescription   = 4096
	MaxFieldName     = 256
	MaxFieldValue    = 1024
	MaxFields        = 25
	MaxEmbeds        = 10
	MaxEmbedsTotal   = 6000
	maxRetryAfter    = 10 * time.Second
	maxAttempts      = 3
	maxErrorBodySize = 64 << 10
)

// Field is one embed field.
type Field struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

// Embed is a Discord rich embed.
type Embed struct {
	Title       string  `json:"title,omitempty"`
	Description string  `json:"description,omitempty"`
	Color       int     `json:"color"`
	Fields      []Field `json:"fields,omitempty"`
}

// Size is the number of characters Discord counts against the 6000
// character limit across all embeds of a message.
func (e Embed) Size() int {
	n := runes(e.Title) + runes(e.Description)
	for _, f := range e.Fields {
		n += runes(f.Name) + runes(f.Value)
	}
	return n
}

// AllowedMentions restricts who a message may ping.
type AllowedMentions struct {
	Parse []string `json:"parse"`
	Roles []string `json:"roles,omitempty"`
	Users []string `json:"users,omitempty"`
}

// Payload is the body of an execute-webhook request.
type Payload struct {
	Username        string          `json:"username,omitempty"`
	AvatarURL       string          `json:"avatar_url,omitempty"`
	Content         string          `json:"content,omitempty"`
	AllowedMentions AllowedMentions `json:"allowed_mentions"`
	Embeds          []Embed         `json:"embeds"`
}

var (
	roleMention = regexp.MustCompile(`<@&(\d+)>`)
	userMention = regexp.MustCompile(`<@!?(\d+)>`)
)

// MentionsFor returns the allowed_mentions object that lets exactly the
// mentions written in content ping, and nothing else.
func MentionsFor(content string) AllowedMentions {
	am := AllowedMentions{Parse: []string{}}
	if strings.Contains(content, "@here") || strings.Contains(content, "@everyone") {
		am.Parse = append(am.Parse, "everyone")
	}
	for _, m := range roleMention.FindAllStringSubmatch(content, -1) {
		am.Roles = appendUnique(am.Roles, m[1])
	}
	for _, m := range userMention.FindAllStringSubmatch(content, -1) {
		am.Users = appendUnique(am.Users, m[1])
	}
	return am
}

// Client posts payloads to Discord webhooks.
type Client struct {
	http      *http.Client
	userAgent string
	// Observe is called once per HTTP attempt with the outcome class:
	// "2xx", "429", "4xx", "5xx" or "error". May be nil.
	Observe func(code string)
	// sleep waits for d or until ctx is done; replaced in tests.
	sleep func(ctx context.Context, d time.Duration) error
	// Backoff is the wait before retry n (1-based) after a 5xx/network error:
	// 1s, then 2s. Exposed so tests can shorten it.
	Backoff func(n int) time.Duration
}

// NewClient returns a client whose individual attempts time out after timeout.
func NewClient(timeout time.Duration, version string) *Client {
	return &Client{
		http: &http.Client{
			Timeout: timeout,
			// Discord webhooks never redirect; following one could send
			// the request somewhere the URL validation did not approve.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		userAgent: "alertmanager-discord-bridge/" + version,
		sleep:     sleepCtx,
		Backoff:   func(n int) time.Duration { return time.Duration(n) * time.Second },
	}
}

// Error is a failed delivery. It never contains the webhook URL.
type Error struct {
	StatusCode int // 0 for network errors
	Attempts   int
	Err        error
}

func (e *Error) Error() string {
	if e.StatusCode != 0 {
		return fmt.Sprintf("discord webhook: HTTP %d after %d attempt(s): %v", e.StatusCode, e.Attempts, e.Err)
	}
	return fmt.Sprintf("discord webhook: after %d attempt(s): %v", e.Attempts, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// Send posts p to webhookURL. It retries 429 responses (honouring
// retry_after, capped at 10s) and 5xx/network errors (1s then 2s backoff),
// up to 3 attempts in total. Other 4xx responses fail immediately.
func (c *Client) Send(ctx context.Context, webhookURL string, p Payload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("discord webhook: encode payload: %w", err)
	}
	var last *Error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		wait, final, err := c.attempt(ctx, webhookURL, body)
		if err == nil {
			return nil
		}
		err.Attempts = attempt
		last = err
		if final || attempt == maxAttempts {
			break
		}
		if wait == 0 {
			wait = c.Backoff(attempt)
		}
		if serr := c.sleep(ctx, wait); serr != nil {
			return &Error{Attempts: attempt, Err: serr}
		}
	}
	return last
}

// attempt performs one POST. On failure it returns how long to wait before
// retrying (0 = use backoff) and whether the failure is final.
func (c *Client) attempt(ctx context.Context, webhookURL string, body []byte) (time.Duration, bool, *Error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		// http.NewRequest errors can quote the URL; do not wrap them.
		return 0, true, &Error{Err: errors.New("invalid webhook URL")}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		c.observe("error")
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, true, &Error{Err: ctxErr}
		}
		return 0, false, &Error{Err: stripURL(err)}
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))

	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		c.observe("2xx")
		return 0, false, nil
	case code == http.StatusTooManyRequests:
		c.observe("429")
		return retryAfter(resp.Header, respBody), false, &Error{StatusCode: code, Err: errors.New("rate limited")}
	case code >= 500:
		c.observe("5xx")
		return 0, false, &Error{StatusCode: code, Err: errors.New(summarize(respBody))}
	case code >= 400:
		c.observe("4xx")
		return 0, true, &Error{StatusCode: code, Err: errors.New(summarize(respBody))}
	default:
		c.observe("error")
		return 0, true, &Error{StatusCode: code, Err: errors.New("unexpected status")}
	}
}

func (c *Client) observe(code string) {
	if c.Observe != nil {
		c.Observe(code)
	}
}

// stripURL removes the request URL from err: *url.Error formats as
// `Post "<url>": <cause>`, and the URL contains the webhook token.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return fmt.Errorf("%s: timeout: %w", ue.Op, ue.Err)
		}
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

// retryAfter reads the wait from the JSON body (seconds, float) or the
// Retry-After header, defaulting to 1s and capped at maxRetryAfter.
func retryAfter(h http.Header, body []byte) time.Duration {
	secs := -1.0
	var rl struct {
		RetryAfter *float64 `json:"retry_after"`
	}
	if json.Unmarshal(body, &rl) == nil && rl.RetryAfter != nil {
		secs = *rl.RetryAfter
	} else if v, err := strconv.ParseFloat(strings.TrimSpace(h.Get("Retry-After")), 64); err == nil {
		secs = v
	}
	if secs < 0 {
		return time.Second
	}
	d := time.Duration(secs * float64(time.Second))
	if d > maxRetryAfter {
		d = maxRetryAfter
	}
	if d <= 0 {
		// Never hammer: a zero wait would fall back to the 5xx backoff.
		d = 100 * time.Millisecond
	}
	return d
}

func summarize(body []byte) string {
	s := strings.TrimSpace(string(body))
	if s == "" {
		return "empty response body"
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

func runes(s string) int { return len([]rune(s)) }
