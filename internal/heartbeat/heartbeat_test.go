package heartbeat

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/render"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type sink struct {
	sent []discord.Payload
	fail int // number of upcoming sends that fail
}

func (s *sink) send(_ context.Context, p discord.Payload) error {
	if s.fail > 0 {
		s.fail--
		return errors.New("discord down")
	}
	s.sent = append(s.sent, p)
	return nil
}

func setup(mention string) (*Monitor, *clock, *sink) {
	c := &clock{t: time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)}
	s := &sink{}
	m := New(Options{Timeout: 5 * time.Minute, Name: "site-b", Username: "Alerts", Mention: mention, Send: s.send, Now: c.now})
	return m, c, s
}

func TestSilentWhileHeartbeatsArrive(t *testing.T) {
	m, c, s := setup("")
	for i := 0; i < 20; i++ {
		c.add(time.Minute)
		m.Beat()
		m.Check(context.Background())
	}
	if len(s.sent) != 0 {
		t.Fatalf("sent %d messages while heartbeats arrived", len(s.sent))
	}
}

func TestNoHeartbeatEverReportsAfterTimeout(t *testing.T) {
	m, c, s := setup("")
	c.add(4*time.Minute + 59*time.Second)
	m.Check(context.Background())
	if len(s.sent) != 0 {
		t.Fatal("reported before the timeout")
	}
	c.add(time.Second)
	m.Check(context.Background())
	if len(s.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(s.sent))
	}
	e := s.sent[0].Embeds[0]
	if e.Color != render.ColorDown || !strings.Contains(e.Title, "DOWN") || !strings.Contains(e.Title, "site-b") {
		t.Errorf("unexpected embed: %+v", e)
	}
	if e.Fields[0].Value != "none since start-up" {
		t.Errorf("last heartbeat field = %q", e.Fields[0].Value)
	}
	if _, missing := m.State(); !missing {
		t.Error("State not missing after the report")
	}
}

func TestReportsOnceThenRecovers(t *testing.T) {
	m, c, s := setup("@here")
	m.Beat()
	c.add(6 * time.Minute)
	for i := 0; i < 5; i++ { // repeated checks while silent: one message only
		m.Check(context.Background())
		c.add(time.Minute)
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d messages while silent, want 1", len(s.sent))
	}
	down := s.sent[0]
	if down.Content != "@here" || len(down.AllowedMentions.Parse) != 1 || down.AllowedMentions.Parse[0] != "everyone" {
		t.Errorf("down message mention = %q %+v", down.Content, down.AllowedMentions)
	}
	if !strings.Contains(down.Embeds[0].Description, "6m0s") {
		t.Errorf("description %q lacks the silence length", down.Embeds[0].Description)
	}

	m.Beat()
	m.Check(context.Background())
	m.Check(context.Background())
	if len(s.sent) != 2 {
		t.Fatalf("sent %d messages after recovery, want 2", len(s.sent))
	}
	up := s.sent[1]
	if up.Embeds[0].Color != render.ColorRecovered || up.Content != "" || len(up.AllowedMentions.Parse) != 0 {
		t.Errorf("recovered message: %+v", up)
	}
	if last, missing := m.State(); missing || !last.Equal(c.now()) {
		t.Errorf("State = %v %v after recovery", last, missing)
	}
}

func TestFailedDeliveryIsRetried(t *testing.T) {
	m, c, s := setup("")
	s.fail = 2
	c.add(5 * time.Minute)
	m.Check(context.Background())
	m.Check(context.Background())
	if _, missing := m.State(); missing {
		t.Fatal("marked missing although Discord refused the message")
	}
	m.Check(context.Background())
	if len(s.sent) != 1 {
		t.Fatalf("sent %d, want 1 after the retries", len(s.sent))
	}
	if _, missing := m.State(); !missing {
		t.Fatal("not missing after delivery")
	}

	s.fail = 1
	m.Beat()
	m.Check(context.Background())
	if _, missing := m.State(); !missing {
		t.Fatal("recovered although the recovery message failed")
	}
	m.Check(context.Background())
	if _, missing := m.State(); missing || len(s.sent) != 2 {
		t.Fatalf("missing=%v sent=%d after the recovery retry", missing, len(s.sent))
	}
}

func TestRunStopsWithContext(t *testing.T) {
	m, _, _ := setup("")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx, time.Millisecond); close(done) }()
	time.Sleep(5 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestInterval(t *testing.T) {
	for _, tc := range []struct{ timeout, want time.Duration }{
		{2 * time.Second, time.Second},
		{30 * time.Second, 6 * time.Second},
		{5 * time.Minute, 15 * time.Second},
	} {
		if got := Interval(tc.timeout); got != tc.want {
			t.Errorf("Interval(%v) = %v, want %v", tc.timeout, got, tc.want)
		}
	}
}
