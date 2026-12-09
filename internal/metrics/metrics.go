// Package metrics keeps the bridge's counters and writes them in the
// Prometheus text exposition format without a client library.
package metrics

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const prefix = "alertmanager_discord_bridge_"

// Label values, pre-registered so every series exists from start-up.
var (
	RequestResults   = []string{"ok", "bad_request", "unauthorized", "unknown_channel", "discord_error"}
	AlertLevels      = []string{"down", "warning", "recovered"}
	DiscordCodes     = []string{"2xx", "429", "4xx", "5xx", "error"}
	HeartbeatResults = []string{"ok", "unauthorized", "bad_request"}
)

type counter struct {
	name, help, label string
	values            map[string]uint64
}

func newCounter(name, help, label string, init []string) *counter {
	c := &counter{name: prefix + name, help: help, label: label, values: map[string]uint64{}}
	for _, v := range init {
		c.values[v] = 0
	}
	return c
}

// Metrics is safe for concurrent use.
type Metrics struct {
	mu       sync.Mutex
	version  string
	requests *counter
	alerts   *counter
	discord  *counter
	hb       *counter
	// hbState, when set, reports the heartbeat gauges (dead man's switch on).
	hbState func() (last time.Time, missing bool)
}

// New returns zeroed metrics for the given build version.
func New(version string) *Metrics {
	return &Metrics{
		version:  version,
		requests: newCounter("requests_total", "Webhook requests handled, by result.", "result", RequestResults),
		alerts:   newCounter("alerts_total", "Alerts rendered, by level.", "level", AlertLevels),
		discord:  newCounter("discord_requests_total", "HTTP attempts against Discord, by outcome.", "code", DiscordCodes),
		hb:       newCounter("heartbeats_total", "Heartbeat requests handled, by result.", "result", HeartbeatResults),
	}
}

func (m *Metrics) inc(c *counter, v string) {
	m.mu.Lock()
	c.values[v]++
	m.mu.Unlock()
}

// Request counts one webhook request by result.
func (m *Metrics) Request(result string) { m.inc(m.requests, result) }

// Alert counts one rendered alert by level.
func (m *Metrics) Alert(level string) { m.inc(m.alerts, level) }

// Discord counts one Discord HTTP attempt by outcome class.
func (m *Metrics) Discord(code string) { m.inc(m.discord, code) }

// Heartbeat counts one heartbeat request by result.
func (m *Metrics) Heartbeat(result string) { m.inc(m.hb, result) }

// SetHeartbeatState enables the heartbeat gauges, read from state at
// every scrape.
func (m *Metrics) SetHeartbeatState(state func() (last time.Time, missing bool)) {
	m.mu.Lock()
	m.hbState = state
	m.mu.Unlock()
}

// Write writes all metrics in text exposition format.
func (m *Metrics) Write(w io.Writer) error {
	var b strings.Builder
	m.mu.Lock()
	for _, c := range []*counter{m.requests, m.alerts, m.discord, m.hb} {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n", c.name, c.help, c.name)
		keys := make([]string, 0, len(c.values))
		for k := range c.values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s{%s=\"%s\"} %d\n", c.name, c.label, escape(k), c.values[k])
		}
	}
	state := m.hbState
	m.mu.Unlock()
	if state != nil {
		last, missing := state()
		ts := 0.0
		if !last.IsZero() {
			ts = float64(last.UnixNano()) / 1e9
		}
		miss := 0
		if missing {
			miss = 1
		}
		n := prefix + "heartbeat_last_received_timestamp_seconds"
		fmt.Fprintf(&b, "# HELP %s Unix time of the last heartbeat, 0 before the first.\n# TYPE %s gauge\n%s %g\n", n, n, n, ts)
		n = prefix + "heartbeat_missing"
		fmt.Fprintf(&b, "# HELP %s 1 while the heartbeat is reported missing.\n# TYPE %s gauge\n%s %d\n", n, n, n, miss)
	}
	name := prefix + "build_info"
	fmt.Fprintf(&b, "# HELP %s Build information.\n# TYPE %s gauge\n%s{version=\"%s\"} 1\n", name, name, name, escape(m.version))
	_, err := io.WriteString(w, b.String())
	return err
}

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = m.Write(w)
	})
}

func escape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}
