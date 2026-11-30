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
)

const prefix = "alertmanager_discord_bridge_"

// Label values, pre-registered so every series exists from start-up.
var (
	RequestResults = []string{"ok", "bad_request", "unauthorized", "unknown_channel", "discord_error"}
	AlertLevels    = []string{"down", "warning", "recovered"}
	DiscordCodes   = []string{"2xx", "429", "4xx", "5xx", "error"}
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
}

// New returns zeroed metrics for the given build version.
func New(version string) *Metrics {
	return &Metrics{
		version:  version,
		requests: newCounter("requests_total", "Webhook requests handled, by result.", "result", RequestResults),
		alerts:   newCounter("alerts_total", "Alerts rendered, by level.", "level", AlertLevels),
		discord:  newCounter("discord_requests_total", "HTTP attempts against Discord, by outcome.", "code", DiscordCodes),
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

// Write writes all metrics in text exposition format.
func (m *Metrics) Write(w io.Writer) error {
	var b strings.Builder
	m.mu.Lock()
	for _, c := range []*counter{m.requests, m.alerts, m.discord} {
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
	m.mu.Unlock()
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
