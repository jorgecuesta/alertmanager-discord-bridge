// Package heartbeat implements a dead man's switch: Alertmanager sends an
// always-firing alert (kube-prometheus' Watchdog) to POST /heartbeat on a
// short repeat interval, and the bridge posts to Discord when those
// heartbeats stop arriving, and again when they come back.
//
// Run the watcher outside the failure domain it watches (another node or
// site): a bridge that dies together with Alertmanager cannot report it.
package heartbeat

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/render"
)

// SendFunc delivers one Discord message.
type SendFunc func(ctx context.Context, p discord.Payload) error

// Monitor tracks heartbeats. It is safe for concurrent use.
type Monitor struct {
	timeout  time.Duration
	name     string
	username string
	avatar   string
	mention  string
	send     SendFunc
	now      func() time.Time
	log      *slog.Logger

	mu      sync.Mutex
	last    time.Time // last heartbeat, or start-up time before the first one
	seen    bool      // at least one heartbeat received
	missing bool      // the "missing" message was delivered
}

// Options configures a Monitor.
type Options struct {
	Timeout   time.Duration
	Name      string // shown in messages to tell watchers apart; may be empty
	Username  string
	AvatarURL string
	Mention   string // put in the "missing" message only
	Send      SendFunc
	Now       func() time.Time // defaults to time.Now
	Log       *slog.Logger
}

// New returns a Monitor whose clock starts now: if no heartbeat ever
// arrives, it reports after one timeout, so a pipeline that was broken from
// the start is not mistaken for a healthy one.
func New(o Options) *Monitor {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Monitor{
		timeout: o.Timeout, name: o.Name, username: o.Username, avatar: o.AvatarURL,
		mention: o.Mention, send: o.Send, now: o.Now, log: o.Log, last: o.Now(),
	}
}

// Beat records one heartbeat.
func (m *Monitor) Beat() {
	m.mu.Lock()
	m.last, m.seen = m.now(), true
	m.mu.Unlock()
}

// State returns the last heartbeat time (zero if none yet) and whether the
// heartbeat is currently reported missing.
func (m *Monitor) State() (last time.Time, missing bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen {
		last = m.last
	}
	return last, m.missing
}

// Check compares the last heartbeat with the timeout and posts on a state
// change. The state only flips once Discord accepted the message, so a
// failed post is retried on the next Check.
func (m *Monitor) Check(ctx context.Context) {
	m.mu.Lock()
	last, seen, missing := m.last, m.seen, m.missing
	m.mu.Unlock()

	silent := m.now().Sub(last)
	switch {
	case !missing && silent >= m.timeout:
		if err := m.send(ctx, m.payload(true, last, seen, silent)); err != nil {
			m.log.Error("heartbeat missing, Discord delivery failed", "error", err, "silent", silent.Round(time.Second).String())
			return
		}
		m.log.Error("heartbeat missing, reported", "silent", silent.Round(time.Second).String())
		m.setMissing(true)
	case missing && silent < m.timeout:
		if err := m.send(ctx, m.payload(false, last, seen, silent)); err != nil {
			m.log.Error("heartbeat back, Discord delivery failed", "error", err)
			return
		}
		m.log.Info("heartbeat back, reported")
		m.setMissing(false)
	}
}

func (m *Monitor) setMissing(v bool) {
	m.mu.Lock()
	m.missing = v
	m.mu.Unlock()
}

// Run calls Check every interval until ctx is done.
func (m *Monitor) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Check(ctx)
		}
	}
}

// Interval is the Check period used for a timeout: a fifth of it, between
// 1s and 15s.
func Interval(timeout time.Duration) time.Duration {
	return min(max(timeout/5, time.Second), 15*time.Second)
}

func (m *Monitor) payload(down bool, last time.Time, seen bool, silent time.Duration) discord.Payload {
	who := ""
	if m.name != "" {
		who = " (" + m.name + ")"
	}
	since := "none since start-up"
	if seen {
		since = last.UTC().Format(time.RFC3339)
	}
	e := discord.Embed{
		Title:       render.Truncate("🟢 RECOVERED · Alertmanager heartbeat"+who, discord.MaxTitle),
		Description: "Heartbeats are arriving again.",
		Color:       render.ColorRecovered,
		Fields:      []discord.Field{{Name: "Last heartbeat", Value: since, Inline: true}},
	}
	if down {
		e.Title = render.Truncate("🔴 DOWN · Alertmanager heartbeat missing"+who, discord.MaxTitle)
		e.Description = fmt.Sprintf("No heartbeat for %s. Alerts may not be reaching Discord: check Prometheus and Alertmanager.",
			silent.Round(time.Second))
		e.Color = render.ColorDown
	}
	p := discord.Payload{
		Username:        m.username,
		AvatarURL:       m.avatar,
		AllowedMentions: discord.AllowedMentions{Parse: []string{}},
		Embeds:          []discord.Embed{e},
	}
	if down && m.mention != "" {
		p.Content = m.mention
		p.AllowedMentions = discord.MentionsFor(m.mention)
	}
	return p
}
