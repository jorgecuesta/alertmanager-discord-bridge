package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const secretPath = "/api/webhooks/123/super-secret-token"

type recorder struct {
	mu     sync.Mutex
	sleeps []time.Duration
	codes  []string
}

func (r *recorder) sleep(_ context.Context, d time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sleeps = append(r.sleeps, d)
	return nil
}

func (r *recorder) observe(c string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.codes = append(r.codes, c)
}

func newTestClient(timeout time.Duration) (*Client, *recorder) {
	rec := &recorder{}
	c := NewClient(timeout, "1.2.3")
	c.sleep = rec.sleep
	c.Observe = rec.observe
	return c, rec
}

// sequence returns a handler that replies with the given responses in order.
func sequence(t *testing.T, steps ...func(http.ResponseWriter)) (http.HandlerFunc, *int) {
	t.Helper()
	n := 0
	var mu sync.Mutex
	return func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		i := n
		n++
		mu.Unlock()
		if i >= len(steps) {
			t.Errorf("unexpected request %d", i+1)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		steps[i](w)
	}, &n
}

func status(code int, body string, headers ...string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func TestSendSuccess(t *testing.T) {
	var got Payload
	var ua, ct string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua, ct = r.Header.Get("User-Agent"), r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c, rec := newTestClient(time.Second)
	p := Payload{Username: "u", Embeds: []Embed{{Title: "t", Color: 1}}, AllowedMentions: AllowedMentions{Parse: []string{}}}
	if err := c.Send(context.Background(), srv.URL+secretPath, p); err != nil {
		t.Fatal(err)
	}
	if ua != "alertmanager-discord-bridge/1.2.3" || ct != "application/json" {
		t.Errorf("headers: UA %q, CT %q", ua, ct)
	}
	if !reflect.DeepEqual(got, p) {
		t.Errorf("payload = %+v", got)
	}
	if !reflect.DeepEqual(rec.codes, []string{"2xx"}) {
		t.Errorf("codes = %v", rec.codes)
	}
}

func TestPayloadJSONShape(t *testing.T) {
	b, err := json.Marshal(Payload{Embeds: []Embed{}, AllowedMentions: AllowedMentions{Parse: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"allowed_mentions":{"parse":[]},"embeds":[]}`; string(b) != want {
		t.Errorf("json = %s, want %s", b, want)
	}
}

func TestRetries(t *testing.T) {
	tests := []struct {
		name       string
		steps      []func(http.ResponseWriter)
		wantErr    string
		wantCalls  int
		wantSleeps []time.Duration
		wantCodes  []string
	}{
		{
			name:       "429 body retry_after then success",
			steps:      []func(http.ResponseWriter){status(429, `{"retry_after": 1.5, "global": false}`), status(204, "")},
			wantCalls:  2,
			wantSleeps: []time.Duration{1500 * time.Millisecond},
			wantCodes:  []string{"429", "2xx"},
		},
		{
			name:       "429 header retry-after",
			steps:      []func(http.ResponseWriter){status(429, "", "Retry-After", "2"), status(200, "")},
			wantCalls:  2,
			wantSleeps: []time.Duration{2 * time.Second},
			wantCodes:  []string{"429", "2xx"},
		},
		{
			name:       "429 capped at 10s",
			steps:      []func(http.ResponseWriter){status(429, `{"retry_after": 3600}`), status(204, "")},
			wantCalls:  2,
			wantSleeps: []time.Duration{10 * time.Second},
			wantCodes:  []string{"429", "2xx"},
		},
		{
			name:       "429 without hint waits 1s",
			steps:      []func(http.ResponseWriter){status(429, "nope"), status(204, "")},
			wantCalls:  2,
			wantSleeps: []time.Duration{time.Second},
			wantCodes:  []string{"429", "2xx"},
		},
		{
			name:       "429 zero retry_after waits a little",
			steps:      []func(http.ResponseWriter){status(429, `{"retry_after": 0}`), status(204, "")},
			wantCalls:  2,
			wantSleeps: []time.Duration{100 * time.Millisecond},
			wantCodes:  []string{"429", "2xx"},
		},
		{
			name:       "429 three times gives up",
			steps:      []func(http.ResponseWriter){status(429, `{"retry_after": 0.5}`), status(429, `{"retry_after": 0.5}`), status(429, `{"retry_after": 0.5}`)},
			wantErr:    "HTTP 429 after 3 attempt(s)",
			wantCalls:  3,
			wantSleeps: []time.Duration{500 * time.Millisecond, 500 * time.Millisecond},
			wantCodes:  []string{"429", "429", "429"},
		},
		{
			name:       "5xx backoff 1s then 2s",
			steps:      []func(http.ResponseWriter){status(502, "bad gateway"), status(503, ""), status(500, "boom")},
			wantErr:    "HTTP 500 after 3 attempt(s): boom",
			wantCalls:  3,
			wantSleeps: []time.Duration{time.Second, 2 * time.Second},
			wantCodes:  []string{"5xx", "5xx", "5xx"},
		},
		{
			name:       "5xx then success",
			steps:      []func(http.ResponseWriter){status(500, ""), status(204, "")},
			wantCalls:  2,
			wantSleeps: []time.Duration{time.Second},
			wantCodes:  []string{"5xx", "2xx"},
		},
		{
			name:      "4xx fails immediately",
			steps:     []func(http.ResponseWriter){status(400, `{"message": "Invalid Form Body", "code": 50035}`)},
			wantErr:   "HTTP 400 after 1 attempt(s): {\"message\": \"Invalid Form Body\"",
			wantCalls: 1,
			wantCodes: []string{"4xx"},
		},
		{
			name:      "4xx long body is summarized",
			steps:     []func(http.ResponseWriter){status(404, strings.Repeat("x", 500))},
			wantErr:   strings.Repeat("x", 200) + "…",
			wantCalls: 1,
			wantCodes: []string{"4xx"},
		},
		{
			name:      "redirect is not followed",
			steps:     []func(http.ResponseWriter){status(302, "", "Location", "http://example.invalid/")},
			wantErr:   "HTTP 302 after 1 attempt(s): unexpected status",
			wantCalls: 1,
			wantCodes: []string{"error"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, calls := sequence(t, tt.steps...)
			srv := httptest.NewServer(h)
			defer srv.Close()
			c, rec := newTestClient(time.Second)
			err := c.Send(context.Background(), srv.URL+secretPath, Payload{})
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if *calls != tt.wantCalls {
				t.Errorf("calls = %d, want %d", *calls, tt.wantCalls)
			}
			if !reflect.DeepEqual(rec.sleeps, tt.wantSleeps) {
				t.Errorf("sleeps = %v, want %v", rec.sleeps, tt.wantSleeps)
			}
			if !reflect.DeepEqual(rec.codes, tt.wantCodes) {
				t.Errorf("codes = %v, want %v", rec.codes, tt.wantCodes)
			}
		})
	}
}

// closedURL returns a URL on a port nothing listens on.
func closedURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "http://" + addr
}

func TestNetworkErrorDoesNotLeakURL(t *testing.T) {
	c, rec := newTestClient(time.Second)
	err := c.Send(context.Background(), closedURL(t)+secretPath, Payload{})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "super-secret-token") || strings.Contains(err.Error(), "/api/webhooks") {
		t.Errorf("error leaks URL: %v", err)
	}
	var de *Error
	if !errors.As(err, &de) || de.Attempts != 3 || de.StatusCode != 0 {
		t.Errorf("error = %#v", err)
	}
	if !reflect.DeepEqual(rec.sleeps, []time.Duration{time.Second, 2 * time.Second}) {
		t.Errorf("sleeps = %v", rec.sleeps)
	}
	if !reflect.DeepEqual(rec.codes, []string{"error", "error", "error"}) {
		t.Errorf("codes = %v", rec.codes)
	}
}

func TestTimeoutDoesNotLeakURL(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	c, _ := newTestClient(50 * time.Millisecond)
	err := c.Send(context.Background(), srv.URL+secretPath, Payload{})
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("err = %v, want timeout", err)
	}
	if strings.Contains(err.Error(), "super-secret-token") {
		t.Errorf("error leaks URL: %v", err)
	}
}

func TestInvalidURLDoesNotLeak(t *testing.T) {
	c, rec := newTestClient(time.Second)
	err := c.Send(context.Background(), "http://bad host/api/webhooks/1/super-secret-token", Payload{})
	if err == nil || strings.Contains(err.Error(), "super-secret-token") {
		t.Fatalf("err = %v", err)
	}
	if len(rec.codes) != 0 {
		t.Errorf("no HTTP attempt expected, got %v", rec.codes)
	}
}

func TestContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()

	c := NewClient(time.Second, "t")
	c.Backoff = func(int) time.Duration { return time.Hour }
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start := time.Now()
	err := c.Send(ctx, srv.URL+secretPath, Payload{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("cancellation not honoured")
	}

	// Already-cancelled context: the request itself fails, final.
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if err := c.Send(ctx, srv.URL+secretPath, Payload{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestMentionsFor(t *testing.T) {
	tests := []struct {
		content string
		want    AllowedMentions
	}{
		{"", AllowedMentions{Parse: []string{}}},
		{"heads up", AllowedMentions{Parse: []string{}}},
		{"@here", AllowedMentions{Parse: []string{"everyone"}}},
		{"@everyone", AllowedMentions{Parse: []string{"everyone"}}},
		{"<@&42>", AllowedMentions{Parse: []string{}, Roles: []string{"42"}}},
		{"<@7> <@!8> <@7>", AllowedMentions{Parse: []string{}, Users: []string{"7", "8"}}},
		{"@here <@&1> <@&2> <@3>", AllowedMentions{Parse: []string{"everyone"}, Roles: []string{"1", "2"}, Users: []string{"3"}}},
	}
	for _, tt := range tests {
		if got := MentionsFor(tt.content); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("MentionsFor(%q) = %+v, want %+v", tt.content, got, tt.want)
		}
	}
}

func TestEmbedSize(t *testing.T) {
	e := Embed{Title: "ab", Description: "é", Fields: []Field{{Name: "n", Value: "vv"}}}
	if e.Size() != 6 {
		t.Errorf("size = %d, want 6", e.Size())
	}
}

func TestSleepCtx(t *testing.T) {
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
