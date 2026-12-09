package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/alertmanager"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/config"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/metrics"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/render"
)

// fakeDiscord records every message and answers with scripted statuses
// (204 once the script is exhausted).
type fakeDiscord struct {
	mu       sync.Mutex
	paths    []string
	payloads []discord.Payload
	script   []int
	srv      *httptest.Server
}

func newFakeDiscord(t *testing.T, script ...int) *fakeDiscord {
	t.Helper()
	f := &fakeDiscord{script: script}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p discord.Payload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Errorf("fake discord: %v", err)
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.payloads = append(f.payloads, p)
		code := http.StatusNoContent
		if len(f.script) > 0 {
			code, f.script = f.script[0], f.script[1:]
		}
		f.mu.Unlock()
		if code == http.StatusTooManyRequests {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, `{"retry_after": 0.01}`)
			return
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

type harness struct {
	handler http.Handler
	discord *fakeDiscord
	metrics *metrics.Metrics
	logs    *bytes.Buffer
}

func newHarness(t *testing.T, env []string, script ...int) *harness {
	t.Helper()
	fd := newFakeDiscord(t, script...)
	base := []string{
		"ALLOW_INSECURE_WEBHOOK_HOST=true",
		"DISCORD_WEBHOOK_URL=" + fd.srv.URL + "/api/webhooks/1/default-secret",
		"DISCORD_WEBHOOK_URL_OPS=" + fd.srv.URL + "/api/webhooks/2/ops-secret",
	}
	cfg, err := config.Load(append(base, env...), nil)
	if err != nil {
		t.Fatal(err)
	}
	m := metrics.New("test")
	client := discord.NewClient(time.Second, "test")
	client.Observe = m.Discord
	client.Backoff = func(int) time.Duration { return time.Millisecond }
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	now := func() time.Time { return time.Date(2026, 11, 30, 12, 5, 0, 0, time.UTC) }
	r := render.New(cfg.BrokenAlerts, cfg.WhereLabels, now)
	return &harness{handler: New(cfg, r, client, m, log).Handler(), discord: fd, metrics: m, logs: logs}
}

func (h *harness) do(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, req)
	return w
}

func (h *harness) metricsText(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	if err := h.metrics.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func alert(status, name, severity string) alertmanager.Alert {
	return alertmanager.Alert{
		Status:      status,
		Labels:      map[string]string{"alertname": name, "severity": severity, "namespace": "ml-demo"},
		Annotations: map[string]string{"summary": name + " summary"},
		StartsAt:    time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
	}
}

func body(t *testing.T, alerts ...alertmanager.Alert) string {
	t.Helper()
	b, err := json.Marshal(alertmanager.Message{Version: "4", Status: "firing", GroupKey: "{}:{}", Alerts: alerts})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRouting(t *testing.T) {
	h := newHarness(t, nil)
	payload := body(t, alert("firing", "X", "warning"))

	if w := h.do("POST", "/alert", payload); w.Code != http.StatusNoContent {
		t.Fatalf("POST /alert = %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/alert/ops", payload); w.Code != http.StatusNoContent {
		t.Fatalf("POST /alert/ops = %d", w.Code)
	}
	if w := h.do("POST", "/alert/nope", payload); w.Code != http.StatusNotFound {
		t.Fatalf("unknown channel = %d, want 404", w.Code)
	}
	if w := h.do("GET", "/alert", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /alert = %d, want 405", w.Code)
	}
	if got := strings.Join(h.discord.paths, ","); got != "/api/webhooks/1/default-secret,/api/webhooks/2/ops-secret" {
		t.Errorf("discord paths = %s", got)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if w := h.do("GET", p, ""); w.Code != http.StatusOK || w.Body.String() != "ok\n" {
			t.Errorf("GET %s = %d %q", p, w.Code, w.Body)
		}
	}
	m := h.metricsText(t)
	for _, want := range []string{
		`alertmanager_discord_bridge_requests_total{result="ok"} 2`,
		`alertmanager_discord_bridge_requests_total{result="unknown_channel"} 1`,
		`alertmanager_discord_bridge_alerts_total{level="warning"} 2`,
		`alertmanager_discord_bridge_discord_requests_total{code="2xx"} 2`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}

func TestPayloadSent(t *testing.T) {
	h := newHarness(t, []string{"DISCORD_USERNAME=Bot", "DISCORD_AVATAR_URL=https://example.com/a.png"})
	if w := h.do("POST", "/alert", body(t, alert("firing", "X", "critical"))); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	p := h.discord.payloads[0]
	if p.Username != "Bot" || p.AvatarURL != "https://example.com/a.png" || len(p.Embeds) != 1 {
		t.Errorf("payload = %+v", p)
	}
	if p.Embeds[0].Title != "🔴 DOWN · X · ml-demo" {
		t.Errorf("title = %q", p.Embeds[0].Title)
	}
}

func TestAuth(t *testing.T) {
	h := newHarness(t, []string{"AUTH_TOKEN=t0ken"})
	payload := body(t, alert("firing", "X", "warning"))
	for _, tt := range []struct {
		header string
		want   int
	}{
		{"", http.StatusUnauthorized},
		{"Bearer wrong", http.StatusUnauthorized},
		{"Bearer t0ken-and-more", http.StatusUnauthorized},
		{"t0ken", http.StatusUnauthorized},
		{"Bearer t0ken", http.StatusNoContent},
	} {
		var w *httptest.ResponseRecorder
		if tt.header == "" {
			w = h.do("POST", "/alert", payload)
		} else {
			w = h.do("POST", "/alert", payload, "Authorization", tt.header)
		}
		if w.Code != tt.want {
			t.Errorf("Authorization %q = %d, want %d", tt.header, w.Code, tt.want)
		}
	}
	// Probes and metrics stay open.
	if w := h.do("GET", "/healthz", ""); w.Code != http.StatusOK {
		t.Errorf("healthz = %d", w.Code)
	}
	if !strings.Contains(h.metricsText(t), `requests_total{result="unauthorized"} 4`) {
		t.Error("unauthorized not counted")
	}
	if strings.Contains(h.logs.String(), "t0ken") {
		t.Error("logs contain the auth token")
	}
}

func TestBadRequests(t *testing.T) {
	h := newHarness(t, []string{"MAX_BODY_BYTES=256"})
	tests := []struct {
		name, body string
		want       int
	}{
		{"not json", "nope", http.StatusBadRequest},
		{"trailing garbage", `{"alerts":[]} {}`, http.StatusBadRequest},
		{"too large", `{"receiver":"` + strings.Repeat("x", 300) + `"}`, http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if w := h.do("POST", "/alert", tt.body); w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
	if !strings.Contains(h.metricsText(t), `requests_total{result="bad_request"} 3`) {
		t.Error("bad requests not counted")
	}
	if len(h.discord.payloads) != 0 {
		t.Error("nothing should reach Discord")
	}
}

func TestEmptyAlerts(t *testing.T) {
	h := newHarness(t, nil)
	if w := h.do("POST", "/alert", body(t)); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	if len(h.discord.payloads) != 0 {
		t.Error("no message expected")
	}
}

func TestDiscord429ThenSuccess(t *testing.T) {
	h := newHarness(t, nil, http.StatusTooManyRequests)
	if w := h.do("POST", "/alert", body(t, alert("firing", "X", "warning"))); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	if len(h.discord.payloads) != 2 {
		t.Errorf("attempts = %d, want 2", len(h.discord.payloads))
	}
	m := h.metricsText(t)
	if !strings.Contains(m, `discord_requests_total{code="429"} 1`) || !strings.Contains(m, `discord_requests_total{code="2xx"} 1`) {
		t.Errorf("metrics:\n%s", m)
	}
}

func TestDiscord500ReturnsError(t *testing.T) {
	h := newHarness(t, nil, 500, 500, 500)
	w := h.do("POST", "/alert", body(t, alert("firing", "X", "warning")))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	if len(h.discord.payloads) != 3 {
		t.Errorf("attempts = %d, want 3", len(h.discord.payloads))
	}
	m := h.metricsText(t)
	if !strings.Contains(m, `requests_total{result="discord_error"} 1`) || !strings.Contains(m, `discord_requests_total{code="5xx"} 3`) {
		t.Errorf("metrics:\n%s", m)
	}
	if strings.Contains(h.logs.String(), "default-secret") || strings.Contains(w.Body.String(), "default-secret") {
		t.Error("webhook URL leaked into logs or response")
	}
}

func TestMentions(t *testing.T) {
	h := newHarness(t, []string{"DISCORD_MENTION=@here", "DISCORD_MENTION_OPS=<@&99>"})
	tests := []struct {
		name        string
		path        string
		alerts      []alertmanager.Alert
		wantContent string
		wantParse   []string
		wantRoles   []string
	}{
		{"warning only", "/alert", []alertmanager.Alert{alert("firing", "X", "warning")}, "", []string{}, nil},
		{"recovered only", "/alert", []alertmanager.Alert{alert("resolved", "X", "critical")}, "", []string{}, nil},
		{"down", "/alert", []alertmanager.Alert{alert("firing", "X", "warning"), alert("firing", "Y", "critical")}, "@here", []string{"everyone"}, nil},
		{"broken set counts as down", "/alert", []alertmanager.Alert{alert("firing", "TargetDown", "warning")}, "@here", []string{"everyone"}, nil},
		{"role mention", "/alert/ops", []alertmanager.Alert{alert("firing", "Y", "critical")}, "<@&99>", []string{}, []string{"99"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := len(h.discord.payloads)
			if w := h.do("POST", tt.path, body(t, tt.alerts...)); w.Code != http.StatusNoContent {
				t.Fatalf("status = %d", w.Code)
			}
			p := h.discord.payloads[n]
			if p.Content != tt.wantContent {
				t.Errorf("content = %q, want %q", p.Content, tt.wantContent)
			}
			if fmt.Sprint(p.AllowedMentions.Parse) != fmt.Sprint(tt.wantParse) || fmt.Sprint(p.AllowedMentions.Roles) != fmt.Sprint(tt.wantRoles) {
				t.Errorf("allowed_mentions = %+v", p.AllowedMentions)
			}
			if p.AllowedMentions.Parse == nil {
				t.Error("parse must be an explicit empty list, not null")
			}
		})
	}
}

func TestChunkedDelivery(t *testing.T) {
	h := newHarness(t, []string{"DISCORD_MENTION=@here"})
	var alerts []alertmanager.Alert
	for i := range 12 {
		sev := "warning"
		if i == 11 {
			sev = "critical"
		}
		alerts = append(alerts, alert("firing", fmt.Sprintf("A%d", i), sev))
	}
	if w := h.do("POST", "/alert", body(t, alerts...)); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	if len(h.discord.payloads) != 2 {
		t.Fatalf("messages = %d, want 2", len(h.discord.payloads))
	}
	first, second := h.discord.payloads[0], h.discord.payloads[1]
	if len(first.Embeds) != 10 || len(second.Embeds) != 2 {
		t.Errorf("embeds per message = %d, %d", len(first.Embeds), len(second.Embeds))
	}
	if first.Content != "" || second.Content != "@here" {
		t.Errorf("mention only on the message with a DOWN embed: %q, %q", first.Content, second.Content)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	h := newHarness(t, nil)
	w := h.do("GET", "/metrics", "")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("status %d, content-type %q", w.Code, w.Header().Get("Content-Type"))
	}
	text := w.Body.String()
	for _, want := range []string{
		"# TYPE alertmanager_discord_bridge_requests_total counter",
		`alertmanager_discord_bridge_requests_total{result="ok"} 0`,
		`alertmanager_discord_bridge_alerts_total{level="down"} 0`,
		`alertmanager_discord_bridge_discord_requests_total{code="error"} 0`,
		"# TYPE alertmanager_discord_bridge_build_info gauge",
		`alertmanager_discord_bridge_build_info{version="test"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("metrics missing %q:\n%s", want, text)
		}
	}
}

type beats struct{ n int }

func (b *beats) Beat() { b.n++ }

func TestHeartbeatEndpoint(t *testing.T) {
	h := newHarness(t, nil)
	if w := h.do("POST", "/heartbeat", "{}"); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /heartbeat with the switch off = %d, want 404", w.Code)
	}

	cfg, err := config.Load([]string{"ALLOW_INSECURE_WEBHOOK_HOST=true", "DISCORD_WEBHOOK_URL=http://x/api/webhooks/1/s",
		"AUTH_TOKEN=tok", "MAX_BODY_BYTES=64"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := metrics.New("test")
	srv := New(cfg, render.New(nil, nil, time.Now), nil, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b := &beats{}
	srv.SetHeartbeat(b)
	handler := srv.Handler()
	post := func(body string, auth string) int {
		req := httptest.NewRequest("POST", "/heartbeat", strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	if code := post("{}", ""); code != http.StatusUnauthorized || b.n != 0 {
		t.Fatalf("unauthenticated heartbeat = %d, beats %d", code, b.n)
	}
	if code := post(strings.Repeat("x", 65), "Bearer tok"); code != http.StatusBadRequest || b.n != 0 {
		t.Fatalf("oversized heartbeat = %d, beats %d", code, b.n)
	}
	if code := post(`{"status":"firing"}`, "Bearer tok"); code != http.StatusNoContent || b.n != 1 {
		t.Fatalf("heartbeat = %d, beats %d", code, b.n)
	}
	var out strings.Builder
	_ = m.Write(&out)
	for _, want := range []string{
		`alertmanager_discord_bridge_heartbeats_total{result="ok"} 1`,
		`alertmanager_discord_bridge_heartbeats_total{result="unauthorized"} 1`,
		`alertmanager_discord_bridge_heartbeats_total{result="bad_request"} 1`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	if strings.Contains(out.String(), "heartbeat_missing") {
		t.Error("heartbeat gauges exported before SetHeartbeatState")
	}
	last := time.Unix(1765231200, 0)
	m.SetHeartbeatState(func() (time.Time, bool) { return last, true })
	out.Reset()
	_ = m.Write(&out)
	for _, want := range []string{
		"alertmanager_discord_bridge_heartbeat_last_received_timestamp_seconds 1.7652312e+09",
		"alertmanager_discord_bridge_heartbeat_missing 1",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("metrics lack %q:\n%s", want, out.String())
		}
	}
}
