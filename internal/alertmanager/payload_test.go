package alertmanager

import (
	"encoding/json"
	"testing"
	"time"
)

// A webhook body as Alertmanager sends it.
const sample = `{
  "version": "4",
  "groupKey": "{}:{alertname=\"KubePodCrashLooping\"}",
  "truncatedAlerts": 0,
  "status": "firing",
  "receiver": "discord",
  "groupLabels": {"alertname": "KubePodCrashLooping"},
  "commonLabels": {"alertname": "KubePodCrashLooping", "namespace": "ml-demo"},
  "commonAnnotations": {"summary": "Pod is crash looping."},
  "externalURL": "http://alertmanager.example:9093",
  "alerts": [
    {
      "status": "firing",
      "labels": {"alertname": "KubePodCrashLooping", "namespace": "ml-demo", "pod": "api-7f9"},
      "annotations": {"summary": "Pod is crash looping."},
      "startsAt": "2026-11-30T12:00:00Z",
      "endsAt": "0001-01-01T00:00:00Z",
      "generatorURL": "http://prometheus.example/graph",
      "fingerprint": "abc123"
    },
    {"status": "resolved", "startsAt": "2026-11-30T10:00:00Z", "endsAt": "2026-11-30T11:00:00Z"}
  ]
}`

func TestDecode(t *testing.T) {
	var m Message
	if err := json.Unmarshal([]byte(sample), &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != "4" || m.Status != StatusFiring || m.Receiver != "discord" || len(m.Alerts) != 2 ||
		m.CommonLabels["namespace"] != "ml-demo" || m.ExternalURL == "" || m.GroupKey == "" {
		t.Fatalf("decoded = %+v", m)
	}
	a := m.Alerts[0]
	if a.Resolved() || a.Labels["pod"] != "api-7f9" || a.Fingerprint != "abc123" ||
		!a.StartsAt.Equal(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)) || !a.EndsAt.IsZero() {
		t.Errorf("alert = %+v", a)
	}
	if !m.Alerts[1].Resolved() {
		t.Error("second alert should be resolved")
	}
}
