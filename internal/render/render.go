// Package render turns Alertmanager alerts into Discord embeds: one embed
// per alert, with a single unambiguous level (DOWN, WARNING or RECOVERED).
package render

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/alertmanager"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
)

// Level is the single severity shown for an alert.
type Level int

// Levels, from least to most urgent display.
const (
	Recovered Level = iota
	Warning
	Down
)

// String returns the metric label value of the level.
func (l Level) String() string {
	switch l {
	case Recovered:
		return "recovered"
	case Down:
		return "down"
	default:
		return "warning"
	}
}

// Colors and labels per level.
const (
	ColorRecovered = 0x2ECC71
	ColorDown      = 0xE74C3C
	ColorWarning   = 0xF1C40F
)

func (l Level) label() string {
	switch l {
	case Recovered:
		return "🟢 RECOVERED"
	case Down:
		return "🔴 DOWN"
	default:
		return "🟡 WARNING"
	}
}

func (l Level) color() int {
	switch l {
	case Recovered:
		return ColorRecovered
	case Down:
		return ColorDown
	default:
		return ColorWarning
	}
}

// Renderer builds embeds. The zero value is not usable; use New.
type Renderer struct {
	broken map[string]bool
	where  []string
	now    func() time.Time
}

// New returns a Renderer. broken is the set of alertnames treated as DOWN
// regardless of severity; where lists the labels shown as inline fields.
// now is the clock (time.Now in production).
func New(broken map[string]bool, where []string, now func() time.Time) *Renderer {
	return &Renderer{broken: broken, where: where, now: now}
}

// Rendered is one alert's embed and level.
type Rendered struct {
	Level Level
	Embed discord.Embed
}

// LevelOf classifies an alert.
func (r *Renderer) LevelOf(a alertmanager.Alert) Level {
	if a.Resolved() {
		return Recovered
	}
	if a.Labels["severity"] == "critical" || r.broken[a.Labels["alertname"]] {
		return Down
	}
	return Warning
}

// Render returns one embed per alert, in input order.
func (r *Renderer) Render(msg alertmanager.Message) []Rendered {
	out := make([]Rendered, 0, len(msg.Alerts))
	for _, a := range msg.Alerts {
		lvl := r.LevelOf(a)
		out = append(out, Rendered{Level: lvl, Embed: r.embed(a, lvl)})
	}
	return out
}

func (r *Renderer) embed(a alertmanager.Alert, lvl Level) discord.Embed {
	alertname := a.Labels["alertname"]
	name := alertname
	if name == "" {
		// Alertmanager always sets alertname; a hand-written payload may not.
		name = "unknown"
	}

	title := lvl.label() + " · " + object(a.Labels, name)
	if ns := a.Labels["namespace"]; ns != "" {
		title += " · " + ns
	}

	what := clean(a.Annotations["summary"])
	if what == "" {
		what = alertname
	}
	if what == "" {
		what = "-"
	}
	whatName := "What"
	if lvl == Recovered {
		whatName = "What happened"
	}
	fields := []discord.Field{{Name: whatName, Value: what}}

	for _, l := range r.where {
		if v := a.Labels[l]; v != "" {
			fields = append(fields, discord.Field{Name: titleCase(l), Value: "`" + v + "`", Inline: true})
		}
	}

	// As in the original prototype: no time field without a start time,
	// and a resolved alert without an end time shows "Since".
	switch now := r.now().UTC(); {
	case a.StartsAt.IsZero():
	case lvl == Recovered && !a.EndsAt.IsZero():
		fields = append(fields, discord.Field{
			Name:   "Lasted",
			Value:  fmt.Sprintf("%s (until %s UTC)", HumanDuration(a.EndsAt.Sub(a.StartsAt)), a.EndsAt.UTC().Format("15:04")),
			Inline: true,
		})
	default:
		fields = append(fields, discord.Field{
			Name:   "Since",
			Value:  fmt.Sprintf("%s UTC (%s)", a.StartsAt.UTC().Format("2006-01-02 15:04"), HumanDuration(now.Sub(a.StartsAt))),
			Inline: true,
		})
	}
	if lvl != Recovered {
		detail := clean(a.Annotations["description"])
		if detail == "" {
			detail = clean(a.Annotations["message"])
		}
		if detail != "" && detail != what {
			fields = append(fields, discord.Field{Name: "Detail", Value: detail})
		}
		if rb := strings.TrimSpace(a.Annotations["runbook_url"]); rb != "" {
			fields = append(fields, discord.Field{
				Name:  "How to fix",
				Value: fmt.Sprintf("[Guide: what %s means and how to fix it](%s)", name, rb),
			})
		}
	}

	if len(fields) > discord.MaxFields {
		fields = fields[:discord.MaxFields]
	}
	for i := range fields {
		fields[i].Name = Truncate(fields[i].Name, discord.MaxFieldName)
		fields[i].Value = Truncate(fields[i].Value, discord.MaxFieldValue)
	}
	return fit(discord.Embed{
		Title:       Truncate(title, discord.MaxTitle),
		Description: Truncate("**Trigger:** `"+name+"`", discord.MaxDescription),
		Color:       lvl.color(),
		Fields:      fields,
	})
}

// object names the thing that is affected. Workload labels win over pod:
// on workload-level kube-state-metrics alerts the pod label is the
// kube-state-metrics pod itself, not the affected one.
func object(l map[string]string, alertname string) string {
	prefixed := []struct{ label, prefix string }{
		{"deployment", "deployment/"},
		{"statefulset", "statefulset/"},
		{"daemonset", "daemonset/"},
		{"job_name", "job/"},
		{"cronjob", "cronjob/"},
		{"persistentvolumeclaim", "pvc/"},
	}
	for _, p := range prefixed {
		if v := l[p.label]; v != "" {
			return p.prefix + v
		}
	}
	if v := l["pod"]; v != "" {
		if c := l["container"]; c != "" {
			return "pod/" + v + " (" + c + ")"
		}
		return "pod/" + v
	}
	if v := l["node"]; v != "" {
		return "node/" + v
	}
	if v := l["instance"]; v != "" {
		return v
	}
	return alertname
}

// clean trims s and removes the " on cluster ." artifact kube-prometheus
// leaves when the cluster label is empty.
func clean(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, " on cluster .", "."))
}

// titleCase turns a label name into a field name: "node" -> "Node",
// "k8s_cluster" -> "K8s Cluster".
func titleCase(label string) string {
	words := strings.FieldsFunc(label, func(r rune) bool { return r == '_' || r == '-' })
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

// HumanDuration formats d as "Ns", "Nm", "Nh Nm" or "Nd Nh".
func HumanDuration(d time.Duration) string {
	s := int64(d / time.Second)
	if s < 0 {
		s = 0
	}
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s < 86400:
		return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
	default:
		return fmt.Sprintf("%dd %dh", s/86400, s%86400/3600)
	}
}

// Truncate shortens s to at most max runes, ending with "…" when cut.
func Truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// fit keeps a single embed within the per-message character budget by
// dropping trailing fields. With the per-part limits already applied, title,
// description and one field total at most 5632 characters, so this always
// ends under 6000. Realistic alerts never get here.
func fit(e discord.Embed) discord.Embed {
	for e.Size() > discord.MaxEmbedsTotal && len(e.Fields) > 1 {
		e.Fields = e.Fields[:len(e.Fields)-1]
	}
	return e
}

// Chunk splits embeds into messages of at most 10 embeds and 6000 total
// characters each, preserving order.
func Chunk(items []Rendered) [][]Rendered {
	var out [][]Rendered
	var cur []Rendered
	size := 0
	for _, it := range items {
		s := it.Embed.Size()
		if len(cur) > 0 && (len(cur) == discord.MaxEmbeds || size+s > discord.MaxEmbedsTotal) {
			out = append(out, cur)
			cur, size = nil, 0
		}
		cur = append(cur, it)
		size += s
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}
