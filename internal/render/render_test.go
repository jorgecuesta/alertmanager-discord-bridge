package render

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/alertmanager"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
)

var (
	start = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	now   = start.Add(5 * time.Minute)
)

func defaultBroken() map[string]bool {
	return map[string]bool{"KubePodCrashLooping": true, "TargetDown": true}
}

func newRenderer(broken map[string]bool, where ...string) *Renderer {
	if where == nil {
		where = []string{"namespace", "node"}
	}
	return New(broken, where, func() time.Time { return now })
}

func firing(labels, annotations map[string]string) alertmanager.Alert {
	return alertmanager.Alert{Status: alertmanager.StatusFiring, Labels: labels, Annotations: annotations, StartsAt: start}
}

func renderOne(t *testing.T, r *Renderer, a alertmanager.Alert) Rendered {
	t.Helper()
	out := r.Render(alertmanager.Message{Alerts: []alertmanager.Alert{a}})
	if len(out) != 1 {
		t.Fatalf("got %d embeds, want 1", len(out))
	}
	return out[0]
}

// TestGolden pins the exact embed for the reference payload.
func TestGolden(t *testing.T) {
	a := firing(map[string]string{
		"alertname": "KubePodCrashLooping",
		"severity":  "warning",
		"namespace": "ml-demo",
		"pod":       "api-7f9",
		"container": "app",
		"node":      "worker-1",
	}, map[string]string{
		"summary":     "Pod is crash looping.",
		"description": "Pod ml-demo/api-7f9 (app) is in waiting state (reason: CrashLoopBackOff).",
		"runbook_url": "https://runbooks.prometheus-operator.dev/runbooks/kubernetes/kubepodcrashlooping",
	})
	got := renderOne(t, newRenderer(map[string]bool{"KubePodCrashLooping": true}), a)
	if got.Level != Down {
		t.Fatalf("level = %v, want down", got.Level)
	}
	want := `{
  "title": "🔴 DOWN · pod/api-7f9 (app) · ml-demo",
  "description": "**Trigger:** ` + "`KubePodCrashLooping`" + `",
  "color": 15158332,
  "fields": [
    {
      "name": "What",
      "value": "Pod is crash looping."
    },
    {
      "name": "Namespace",
      "value": "` + "`ml-demo`" + `",
      "inline": true
    },
    {
      "name": "Node",
      "value": "` + "`worker-1`" + `",
      "inline": true
    },
    {
      "name": "Since",
      "value": "2026-11-30 12:00 UTC (5m)",
      "inline": true
    },
    {
      "name": "Detail",
      "value": "Pod ml-demo/api-7f9 (app) is in waiting state (reason: CrashLoopBackOff)."
    },
    {
      "name": "How to fix",
      "value": "[Guide: what KubePodCrashLooping means and how to fix it](https://runbooks.prometheus-operator.dev/runbooks/kubernetes/kubepodcrashlooping)"
    }
  ]
}`
	b, err := json.MarshalIndent(got.Embed, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Errorf("golden mismatch\n got: %s\nwant: %s", b, want)
	}
}

func TestLevels(t *testing.T) {
	tests := []struct {
		name   string
		status string
		labels map[string]string
		broken map[string]bool
		want   Level
		title  string
		color  int
	}{
		{"critical is down", "firing", map[string]string{"alertname": "X", "severity": "critical"}, nil, Down, "🔴 DOWN · X", ColorDown},
		{"warning is warning", "firing", map[string]string{"alertname": "X", "severity": "warning"}, nil, Warning, "🟡 WARNING · X", ColorWarning},
		{"no severity is warning", "firing", map[string]string{"alertname": "X"}, nil, Warning, "🟡 WARNING · X", ColorWarning},
		{"broken set overrides warning", "firing", map[string]string{"alertname": "TargetDown", "severity": "warning"}, defaultBroken(), Down, "🔴 DOWN · TargetDown", ColorDown},
		{"replaced broken set", "firing", map[string]string{"alertname": "TargetDown", "severity": "warning"}, map[string]bool{"Other": true}, Warning, "🟡 WARNING · TargetDown", ColorWarning},
		{"resolved critical is recovered", "resolved", map[string]string{"alertname": "X", "severity": "critical"}, nil, Recovered, "🟢 RECOVERED · X", ColorRecovered},
		{"resolved broken is recovered", "resolved", map[string]string{"alertname": "TargetDown"}, defaultBroken(), Recovered, "🟢 RECOVERED · TargetDown", ColorRecovered},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := firing(tt.labels, nil)
			a.Status = tt.status
			got := renderOne(t, newRenderer(tt.broken), a)
			if got.Level != tt.want || got.Embed.Title != tt.title || got.Embed.Color != tt.color {
				t.Errorf("got (%v, %q, %#x), want (%v, %q, %#x)", got.Level, got.Embed.Title, got.Embed.Color, tt.want, tt.title, tt.color)
			}
		})
	}
}

func TestLevelString(t *testing.T) {
	for l, want := range map[Level]string{Down: "down", Warning: "warning", Recovered: "recovered"} {
		if l.String() != want {
			t.Errorf("%d.String() = %q, want %q", l, l.String(), want)
		}
	}
}

func TestObjectPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		labels map[string]string
		want   string
	}{
		{"deployment beats ksm pod", map[string]string{"deployment": "api", "pod": "kube-state-metrics-0", "namespace": "ml-demo"}, "deployment/api · ml-demo"},
		{"statefulset", map[string]string{"statefulset": "db", "pod": "ksm"}, "statefulset/db"},
		{"daemonset", map[string]string{"daemonset": "agent"}, "daemonset/agent"},
		{"job", map[string]string{"job_name": "backup-1", "pod": "ksm"}, "job/backup-1"},
		{"cronjob", map[string]string{"cronjob": "backup"}, "cronjob/backup"},
		{"pvc", map[string]string{"persistentvolumeclaim": "data-0", "namespace": "db"}, "pvc/data-0 · db"},
		{"pod with container", map[string]string{"pod": "api-1", "container": "app"}, "pod/api-1 (app)"},
		{"pod without container", map[string]string{"pod": "api-1"}, "pod/api-1"},
		{"node", map[string]string{"node": "worker-1", "instance": "10.0.0.1:9100"}, "node/worker-1"},
		{"instance", map[string]string{"instance": "10.0.0.1:9100"}, "10.0.0.1:9100"},
		{"alertname fallback", map[string]string{}, "Watchdog"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.labels["alertname"] = "Watchdog"
			got := renderOne(t, newRenderer(nil), firing(tt.labels, nil))
			if want := "🟡 WARNING · " + tt.want; got.Embed.Title != want {
				t.Errorf("title = %q, want %q", got.Embed.Title, want)
			}
		})
	}
}

func fieldMap(e discord.Embed) (map[string]discord.Field, []string) {
	m := map[string]discord.Field{}
	var names []string
	for _, f := range e.Fields {
		m[f.Name] = f
		names = append(names, f.Name)
	}
	return m, names
}

func TestWhereLabels(t *testing.T) {
	a := firing(map[string]string{"alertname": "X", "namespace": "ns", "k8s_cluster": "c1", "node": "n1"}, nil)
	got := renderOne(t, newRenderer(nil, "k8s_cluster", "namespace", "zone"), a)
	_, names := fieldMap(got.Embed)
	if want := "What,K8s Cluster,Namespace,Since"; strings.Join(names, ",") != want {
		t.Errorf("fields = %v, want %s", names, want)
	}
	if v := got.Embed.Fields[1]; v.Value != "`c1`" || !v.Inline {
		t.Errorf("where field = %+v", v)
	}
}

func TestFiringFields(t *testing.T) {
	tests := []struct {
		name        string
		alertname   string
		annotations map[string]string
		wantNames   string
		wantWhat    string
		wantDetail  string
	}{
		{
			"summary and cluster artifact", "X",
			map[string]string{"summary": "  Disk full on cluster . ", "description": "Volume is 99% full on cluster ."},
			"What,Since,Detail", "Disk full.", "Volume is 99% full.",
		},
		{"fallback to alertname", "X", nil, "What,Since", "X", ""},
		{"empty alertname", "", nil, "What,Since", "-", ""},
		{"message fallback", "X", map[string]string{"message": "legacy text"}, "What,Since,Detail", "X", "legacy text"},
		{"detail equal to what omitted", "X", map[string]string{"summary": "same", "description": "same"}, "What,Since", "same", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := renderOne(t, newRenderer(nil), firing(map[string]string{"alertname": tt.alertname}, tt.annotations))
			m, names := fieldMap(got.Embed)
			if strings.Join(names, ",") != tt.wantNames {
				t.Errorf("fields = %v, want %s", names, tt.wantNames)
			}
			if m["What"].Value != tt.wantWhat {
				t.Errorf("What = %q, want %q", m["What"].Value, tt.wantWhat)
			}
			if m["Detail"].Value != tt.wantDetail {
				t.Errorf("Detail = %q, want %q", m["Detail"].Value, tt.wantDetail)
			}
		})
	}
}

func TestEmptyAlertnameTitle(t *testing.T) {
	got := renderOne(t, newRenderer(nil), firing(map[string]string{}, nil))
	if got.Embed.Title != "🟡 WARNING · unknown" || got.Embed.Description != "**Trigger:** `unknown`" {
		t.Errorf("got %q / %q", got.Embed.Title, got.Embed.Description)
	}
}

func TestRecovered(t *testing.T) {
	a := firing(map[string]string{"alertname": "KubeJobFailed", "severity": "warning", "namespace": "ops", "job_name": "backup"},
		map[string]string{"summary": "Job failed.", "description": "Job ops/backup failed.", "runbook_url": "https://example.com/rb"})
	a.Status = alertmanager.StatusResolved
	a.EndsAt = start.Add(2*time.Hour + 30*time.Minute)
	got := renderOne(t, newRenderer(nil), a)
	if want := "🟢 RECOVERED · job/backup · ops"; got.Embed.Title != want {
		t.Errorf("title = %q, want %q", got.Embed.Title, want)
	}
	m, names := fieldMap(got.Embed)
	if want := "What happened,Namespace,Lasted"; strings.Join(names, ",") != want {
		t.Errorf("fields = %v, want %s", names, want)
	}
	if want := "2h 30m (until 14:30 UTC)"; m["Lasted"].Value != want {
		t.Errorf("Lasted = %q, want %q", m["Lasted"].Value, want)
	}
}

func TestTimeFieldEdgeCases(t *testing.T) {
	resolvedNoEnd := firing(map[string]string{"alertname": "X"}, nil)
	resolvedNoEnd.Status = alertmanager.StatusResolved
	m, _ := fieldMap(renderOne(t, newRenderer(nil), resolvedNoEnd).Embed)
	if want := "2026-11-30 12:00 UTC (5m)"; m["Since"].Value != want {
		t.Errorf("resolved without endsAt: Since = %q, want %q", m["Since"].Value, want)
	}

	noStart := firing(map[string]string{"alertname": "X"}, nil)
	noStart.StartsAt = time.Time{}
	_, names := fieldMap(renderOne(t, newRenderer(nil), noStart).Embed)
	if strings.Join(names, ",") != "What" {
		t.Errorf("no startsAt: fields = %v, want only What", names)
	}
}

func TestHumanDuration(t *testing.T) {
	tests := map[time.Duration]string{
		-time.Second:                    "0s",
		0:                               "0s",
		59 * time.Second:                "59s",
		60 * time.Second:                "1m",
		59*time.Minute + 59*time.Second: "59m",
		time.Hour:                       "1h 0m",
		23*time.Hour + 59*time.Minute:   "23h 59m",
		24 * time.Hour:                  "1d 0h",
		50*time.Hour + 10*time.Minute:   "2d 2h",
	}
	for d, want := range tests {
		if got := HumanDuration(d); got != want {
			t.Errorf("HumanDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := Truncate("héllo", 5); got != "héllo" {
		t.Errorf("no-op truncate = %q", got)
	}
	if got := Truncate("héllo wörld", 5); got != "héll…" {
		t.Errorf("truncate = %q", got)
	}
}

func TestLimits(t *testing.T) {
	long := strings.Repeat("é", 5000)
	a := firing(map[string]string{"alertname": "X", "namespace": long}, map[string]string{"summary": long, "description": long + "x"})
	e := renderOne(t, newRenderer(nil), a).Embed
	if n := len([]rune(e.Title)); n != discord.MaxTitle {
		t.Errorf("title runes = %d, want %d", n, discord.MaxTitle)
	}
	if !strings.HasSuffix(e.Title, "…") {
		t.Error("truncated title must end with …")
	}
	for _, f := range e.Fields {
		if n := len([]rune(f.Value)); n > discord.MaxFieldValue {
			t.Errorf("field %q has %d runes", f.Name, n)
		}
	}
	if e.Size() > discord.MaxEmbedsTotal {
		t.Errorf("embed size %d over limit", e.Size())
	}
}

func TestMaxFields(t *testing.T) {
	labels := map[string]string{"alertname": "X"}
	var where []string
	for i := range 30 {
		k := "l" + strings.Repeat("x", i)
		labels[k] = "v"
		where = append(where, k)
	}
	e := renderOne(t, newRenderer(nil, where...), firing(labels, nil)).Embed
	if len(e.Fields) != discord.MaxFields {
		t.Errorf("fields = %d, want %d", len(e.Fields), discord.MaxFields)
	}
}

func TestFit(t *testing.T) {
	big := strings.Repeat("a", 1024)
	e := discord.Embed{Title: "t", Description: strings.Repeat("d", 4096)}
	for range 5 {
		e.Fields = append(e.Fields, discord.Field{Name: "n", Value: big})
	}
	got := fit(e)
	if got.Size() > discord.MaxEmbedsTotal {
		t.Errorf("size %d over limit", got.Size())
	}
	if len(got.Fields) != 1 {
		t.Errorf("fields = %d, want 1", len(got.Fields))
	}
}

func sized(n int) Rendered {
	return Rendered{Embed: discord.Embed{Title: strings.Repeat("x", n)}}
}

func TestChunk(t *testing.T) {
	tests := []struct {
		name  string
		items []Rendered
		want  []int
	}{
		{"empty", nil, nil},
		{"one", []Rendered{sized(10)}, []int{1}},
		{"by count", repeat(sized(10), 23), []int{10, 10, 3}},
		{"by size", repeat(sized(2500), 5), []int{2, 2, 1}},
		{"exact size fits", repeat(sized(3000), 2), []int{2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Chunk(tt.items)
			var lens []int
			for _, c := range got {
				lens = append(lens, len(c))
				size := 0
				for _, it := range c {
					size += it.Embed.Size()
				}
				if size > discord.MaxEmbedsTotal || len(c) > discord.MaxEmbeds {
					t.Errorf("chunk over limits: %d embeds, %d chars", len(c), size)
				}
			}
			if !equalInts(lens, tt.want) {
				t.Errorf("chunk sizes = %v, want %v", lens, tt.want)
			}
		})
	}
}

func repeat(r Rendered, n int) []Rendered {
	out := make([]Rendered, n)
	for i := range out {
		out[i] = r
	}
	return out
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
