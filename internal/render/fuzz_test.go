package render

import (
	"encoding/json"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/alertmanager"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
)

// FuzzRender feeds arbitrary webhook bodies through decoding, rendering and
// chunking, and checks that every message stays within Discord's limits.
// The request body is the one input the bridge does not control.
func FuzzRender(f *testing.F) {
	f.Add([]byte(`{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"KubePodCrashLooping","namespace":"ns","pod":"p","container":"c","severity":"warning"},"annotations":{"summary":"s","description":"d","runbook_url":"https://example.com/r"},"startsAt":"2026-11-30T12:00:00Z"}]}`))
	f.Add([]byte(`{"status":"resolved","alerts":[{"status":"resolved","labels":{"alertname":"TargetDown","node":"n"},"startsAt":"2026-11-30T12:00:00Z","endsAt":"2026-11-30T13:00:00Z"}]}`))
	f.Add([]byte(`{"alerts":[{},{"labels":{"deployment":"d"}},{"annotations":{"message":"m"}}]}`))

	r := New(defaultBroken(), []string{"namespace", "node"}, func() time.Time { return now })
	f.Fuzz(func(t *testing.T, body []byte) {
		var msg alertmanager.Message
		if json.Unmarshal(body, &msg) != nil {
			return
		}
		out := r.Render(msg)
		if len(out) != len(msg.Alerts) {
			t.Fatalf("got %d embeds for %d alerts", len(out), len(msg.Alerts))
		}
		for _, it := range out {
			checkEmbed(t, it.Embed)
		}
		total := 0
		for _, c := range Chunk(out) {
			if len(c) == 0 || len(c) > discord.MaxEmbeds {
				t.Fatalf("chunk of %d embeds", len(c))
			}
			size := 0
			for _, it := range c {
				size += it.Embed.Size()
			}
			if size > discord.MaxEmbedsTotal {
				t.Fatalf("chunk of %d characters", size)
			}
			total += len(c)
		}
		if total != len(out) {
			t.Fatalf("chunks hold %d embeds, want %d", total, len(out))
		}
	})
}

func checkEmbed(t *testing.T, e discord.Embed) {
	t.Helper()
	limit := func(what, s string, max int) {
		if n := utf8.RuneCountInString(s); n > max {
			t.Fatalf("%s has %d characters, limit %d", what, n, max)
		}
		if !utf8.ValidString(s) {
			t.Fatalf("%s is not valid UTF-8: %q", what, s)
		}
	}
	limit("title", e.Title, discord.MaxTitle)
	limit("description", e.Description, discord.MaxDescription)
	if len(e.Fields) > discord.MaxFields {
		t.Fatalf("%d fields", len(e.Fields))
	}
	for _, fl := range e.Fields {
		limit("field name", fl.Name, discord.MaxFieldName)
		limit("field value", fl.Value, discord.MaxFieldValue)
		if fl.Name == "" || fl.Value == "" {
			t.Fatalf("empty field %+v", fl)
		}
	}
	if e.Size() > discord.MaxEmbedsTotal {
		t.Fatalf("embed of %d characters", e.Size())
	}
}

// FuzzTruncate checks that Truncate never exceeds its limit and leaves
// strings that already fit untouched.
func FuzzTruncate(f *testing.F) {
	f.Add("hello", 3)
	f.Add("ñandú 🦆", 4)
	f.Add("", 1)
	f.Fuzz(func(t *testing.T, s string, max int) {
		if max < 1 || max > 8192 {
			return
		}
		got := Truncate(s, max)
		if n := utf8.RuneCountInString(got); n > max {
			t.Fatalf("Truncate(%q, %d) has %d runes", s, max, n)
		}
		if utf8.RuneCountInString(s) <= max && got != s {
			t.Fatalf("Truncate(%q, %d) changed a string that fits: %q", s, max, got)
		}
	})
}
