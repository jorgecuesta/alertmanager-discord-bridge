package metrics

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestExposition(t *testing.T) {
	m := New(`v1 "x"\`)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			m.Request("ok")
			m.Alert("down")
			m.Discord("429")
		})
	}
	wg.Wait()
	var b strings.Builder
	if err := m.Write(&b); err != nil {
		t.Fatal(err)
	}
	want := `# HELP alertmanager_discord_bridge_requests_total Webhook requests handled, by result.
# TYPE alertmanager_discord_bridge_requests_total counter
alertmanager_discord_bridge_requests_total{result="bad_request"} 0
alertmanager_discord_bridge_requests_total{result="discord_error"} 0
alertmanager_discord_bridge_requests_total{result="ok"} 50
alertmanager_discord_bridge_requests_total{result="unauthorized"} 0
alertmanager_discord_bridge_requests_total{result="unknown_channel"} 0
# HELP alertmanager_discord_bridge_alerts_total Alerts rendered, by level.
# TYPE alertmanager_discord_bridge_alerts_total counter
alertmanager_discord_bridge_alerts_total{level="down"} 50
alertmanager_discord_bridge_alerts_total{level="recovered"} 0
alertmanager_discord_bridge_alerts_total{level="warning"} 0
# HELP alertmanager_discord_bridge_discord_requests_total HTTP attempts against Discord, by outcome.
# TYPE alertmanager_discord_bridge_discord_requests_total counter
alertmanager_discord_bridge_discord_requests_total{code="2xx"} 0
alertmanager_discord_bridge_discord_requests_total{code="429"} 50
alertmanager_discord_bridge_discord_requests_total{code="4xx"} 0
alertmanager_discord_bridge_discord_requests_total{code="5xx"} 0
alertmanager_discord_bridge_discord_requests_total{code="error"} 0
# HELP alertmanager_discord_bridge_heartbeats_total Heartbeat requests handled, by result.
# TYPE alertmanager_discord_bridge_heartbeats_total counter
alertmanager_discord_bridge_heartbeats_total{result="bad_request"} 0
alertmanager_discord_bridge_heartbeats_total{result="ok"} 0
alertmanager_discord_bridge_heartbeats_total{result="unauthorized"} 0
# HELP alertmanager_discord_bridge_build_info Build information.
# TYPE alertmanager_discord_bridge_build_info gauge
alertmanager_discord_bridge_build_info{version="v1 \"x\"\\"} 1
`
	if b.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestWriteError(t *testing.T) {
	if err := New("x").Write(failWriter{}); err == nil {
		t.Error("expected write error")
	}
}
