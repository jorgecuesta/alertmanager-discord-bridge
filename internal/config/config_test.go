package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	hookA = "https://discord.com/api/webhooks/111/secret-token-a"
	hookB = "https://ptb.discord.com/api/webhooks/222/secret-token-b"
)

func noFile(string) ([]byte, error) { return nil, errors.New("unexpected file read") }

func load(t *testing.T, env ...string) (*Config, error) {
	t.Helper()
	return Load(env, noFile)
}

func mustLoad(t *testing.T, env ...string) *Config {
	t.Helper()
	cfg, err := load(t, env...)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestDefaults(t *testing.T) {
	cfg := mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA, "UNRELATED=1", "NOEQUALS")
	if cfg.Username != "Alertmanager" || cfg.AvatarURL != "" || cfg.ListenAddr != ":8080" ||
		cfg.MaxBodyBytes != 1<<20 || cfg.DiscordTimeout != 10*time.Second || cfg.LogLevel != slog.LevelInfo ||
		cfg.AuthToken != "" || cfg.InsecureWebhookHost {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.WhereLabels, []string{"namespace", "node"}) {
		t.Errorf("where = %v", cfg.WhereLabels)
	}
	if len(cfg.BrokenAlerts) != len(DefaultBrokenAlerts) || !cfg.BrokenAlerts["KubePodCrashLooping"] {
		t.Errorf("broken = %v", cfg.BrokenAlerts)
	}
	if ch := cfg.Channels[DefaultChannel]; ch.WebhookURL != hookA || ch.Mention != "" {
		t.Errorf("default channel = %+v", ch)
	}
}

func TestOverrides(t *testing.T) {
	cfg := mustLoad(t,
		"DISCORD_WEBHOOK_URL="+hookA,
		"DISCORD_USERNAME=Bot",
		"DISCORD_AVATAR_URL=https://example.com/a.png",
		"LISTEN_ADDR=127.0.0.1:9000",
		"MAX_BODY_BYTES=2048",
		"DISCORD_TIMEOUT=3s",
		"LOG_LEVEL=debug",
		"WHERE_LABELS= namespace , ,zone",
		"AUTH_TOKEN=s3cret",
	)
	if cfg.Username != "Bot" || cfg.AvatarURL != "https://example.com/a.png" || cfg.ListenAddr != "127.0.0.1:9000" ||
		cfg.MaxBodyBytes != 2048 || cfg.DiscordTimeout != 3*time.Second || cfg.LogLevel != slog.LevelDebug ||
		cfg.AuthToken != "s3cret" {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.WhereLabels, []string{"namespace", "zone"}) {
		t.Errorf("where = %v", cfg.WhereLabels)
	}
}

func TestEmptyWhereLabels(t *testing.T) {
	cfg := mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA, "WHERE_LABELS=")
	if len(cfg.WhereLabels) != 0 {
		t.Errorf("where = %v, want none", cfg.WhereLabels)
	}
}

func TestChannelsAndMentions(t *testing.T) {
	cfg := mustLoad(t,
		"DISCORD_WEBHOOK_URL="+hookA,
		"DISCORD_WEBHOOK_URL_ML_DEMO="+hookB,
		"DISCORD_MENTION=@here",
		"DISCORD_MENTION_ML_DEMO=<@&123>",
	)
	if got := cfg.ChannelNames(); !reflect.DeepEqual(got, []string{"", "ml-demo"}) {
		t.Fatalf("channels = %q", got)
	}
	if ch := cfg.Channels["ml-demo"]; ch.WebhookURL != hookB || ch.Mention != "<@&123>" || ch.Name != "ml-demo" {
		t.Errorf("ml-demo = %+v", ch)
	}
	if cfg.Channels[""].Mention != "@here" {
		t.Errorf("default mention = %q", cfg.Channels[""].Mention)
	}
}

func TestNamedChannelOnly(t *testing.T) {
	cfg := mustLoad(t, "DISCORD_WEBHOOK_URL_OPS="+hookA)
	if _, ok := cfg.Channels[DefaultChannel]; ok {
		t.Error("default channel must not exist")
	}
	if _, ok := cfg.Channels["ops"]; !ok {
		t.Error("ops channel missing")
	}
}

func TestBrokenAlerts(t *testing.T) {
	cfg := mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA, "BROKEN_ALERTS=A, B", "BROKEN_ALERTS_EXTRA=C")
	if !reflect.DeepEqual(cfg.BrokenAlerts, map[string]bool{"A": true, "B": true, "C": true}) {
		t.Errorf("broken = %v", cfg.BrokenAlerts)
	}
	cfg = mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA, "BROKEN_ALERTS_EXTRA=MyAppDown")
	if !cfg.BrokenAlerts["MyAppDown"] || !cfg.BrokenAlerts["TargetDown"] {
		t.Errorf("extra must append to defaults: %v", cfg.BrokenAlerts)
	}
	cfg = mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA, "BROKEN_ALERTS=")
	if len(cfg.BrokenAlerts) != 0 {
		t.Errorf("empty BROKEN_ALERTS must clear the set: %v", cfg.BrokenAlerts)
	}
}

func TestAuthTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("  file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load([]string{"DISCORD_WEBHOOK_URL=" + hookA, "AUTH_TOKEN_FILE=" + path}, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthToken != "file-token" {
		t.Errorf("token = %q", cfg.AuthToken)
	}

	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load([]string{"DISCORD_WEBHOOK_URL=" + hookA, "AUTH_TOKEN_FILE=" + empty}, os.ReadFile); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty token file: err = %v", err)
	}
	if _, err := Load([]string{"DISCORD_WEBHOOK_URL=" + hookA, "AUTH_TOKEN_FILE=/does/not/exist"}, os.ReadFile); err == nil {
		t.Error("missing token file must fail")
	}
}

func TestInsecureHost(t *testing.T) {
	cfg := mustLoad(t, "DISCORD_WEBHOOK_URL=http://127.0.0.1:1234/hook", "ALLOW_INSECURE_WEBHOOK_HOST=true")
	if !cfg.InsecureWebhookHost {
		t.Error("insecure flag not set")
	}
}

func TestValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want string
	}{
		{"no webhook", nil, "no Discord webhook configured"},
		{"empty webhook", []string{"DISCORD_WEBHOOK_URL="}, "empty webhook URL"},
		{"http scheme", []string{"DISCORD_WEBHOOK_URL=http://discord.com/api/webhooks/1/x"}, "must use https"},
		{"foreign host", []string{"DISCORD_WEBHOOK_URL=https://evil.example/api/webhooks/1/x"}, "host must be"},
		{"lookalike host", []string{"DISCORD_WEBHOOK_URL=https://discord.com.evil.example/api/webhooks/1/x"}, "host must be"},
		{"port", []string{"DISCORD_WEBHOOK_URL=https://discord.com:8443/api/webhooks/1/x"}, "host must be"},
		{"userinfo", []string{"DISCORD_WEBHOOK_URL=https://u:p@discord.com/api/webhooks/1/x"}, "host must be"},
		{"bad path", []string{"DISCORD_WEBHOOK_URL=https://discord.com/api/v10/users"}, "path must start"},
		{"unparsable", []string{"DISCORD_WEBHOOK_URL=https://discord.com/%zz"}, "not a valid URL"},
		{"insecure relative", []string{"DISCORD_WEBHOOK_URL=/hook", "ALLOW_INSECURE_WEBHOOK_HOST=true"}, "absolute http(s)"},
		{"bad insecure bool", []string{"DISCORD_WEBHOOK_URL=" + hookA, "ALLOW_INSECURE_WEBHOOK_HOST=maybe"}, "not a boolean"},
		{"bad channel suffix", []string{"DISCORD_WEBHOOK_URL_ml=" + hookA}, "channel suffix"},
		{"bad mention suffix", []string{"DISCORD_WEBHOOK_URL=" + hookA, "DISCORD_MENTION_a-b=x"}, "channel suffix"},
		{"mention for unknown channel", []string{"DISCORD_WEBHOOK_URL=" + hookA, "DISCORD_MENTION_OPS=@here"}, "DISCORD_MENTION_OPS: no webhook"},
		{"default mention without default", []string{"DISCORD_WEBHOOK_URL_OPS=" + hookA, "DISCORD_MENTION=@here"}, "DISCORD_MENTION: no webhook"},
		{"mention too long", []string{"DISCORD_WEBHOOK_URL=" + hookA, "DISCORD_MENTION=" + strings.Repeat("x", 2001)}, "longer than"},
		{"avatar", []string{"DISCORD_WEBHOOK_URL=" + hookA, "DISCORD_AVATAR_URL=ftp://x"}, "DISCORD_AVATAR_URL"},
		{"token and file", []string{"DISCORD_WEBHOOK_URL=" + hookA, "AUTH_TOKEN=a", "AUTH_TOKEN_FILE=/x"}, "mutually exclusive"},
		{"listen addr", []string{"DISCORD_WEBHOOK_URL=" + hookA, "LISTEN_ADDR=8080"}, "LISTEN_ADDR"},
		{"max body", []string{"DISCORD_WEBHOOK_URL=" + hookA, "MAX_BODY_BYTES=0"}, "MAX_BODY_BYTES"},
		{"timeout", []string{"DISCORD_WEBHOOK_URL=" + hookA, "DISCORD_TIMEOUT=10"}, "DISCORD_TIMEOUT"},
		{"log level", []string{"DISCORD_WEBHOOK_URL=" + hookA, "LOG_LEVEL=loud"}, "LOG_LEVEL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, tt.env...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
			for _, kv := range tt.env {
				if _, v, _ := strings.Cut(kv, "="); strings.Contains(v, "/api/webhooks/") && strings.Contains(err.Error(), v) {
					t.Errorf("error leaks the webhook URL: %v", err)
				}
			}
		})
	}
}

func TestErrorsAreJoinedInStableOrder(t *testing.T) {
	env := []string{"DISCORD_WEBHOOK_URL_B=x", "DISCORD_WEBHOOK_URL_A=y", "LOG_LEVEL=loud"}
	_, err1 := load(t, env...)
	_, err2 := load(t, env[2], env[1], env[0])
	if err1 == nil || err2 == nil || err1.Error() != err2.Error() {
		t.Fatalf("errors differ:\n%v\n---\n%v", err1, err2)
	}
	if strings.Index(err1.Error(), "_A") > strings.Index(err1.Error(), "_B") {
		t.Errorf("errors not sorted: %v", err1)
	}
}

func TestHeartbeat(t *testing.T) {
	cfg := mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA)
	if cfg.HeartbeatTimeout != 0 {
		t.Errorf("heartbeat on by default: %v", cfg.HeartbeatTimeout)
	}
	cfg = mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA, "DISCORD_WEBHOOK_URL_ML_DEMO="+hookB,
		"HEARTBEAT_TIMEOUT=5m", "HEARTBEAT_CHANNEL=ml-demo", "HEARTBEAT_NAME=site-b")
	if cfg.HeartbeatTimeout != 5*time.Minute || cfg.HeartbeatChannel != "ml-demo" || cfg.HeartbeatName != "site-b" {
		t.Errorf("heartbeat config = %v %q %q", cfg.HeartbeatTimeout, cfg.HeartbeatChannel, cfg.HeartbeatName)
	}
	cfg = mustLoad(t, "DISCORD_WEBHOOK_URL="+hookA, "HEARTBEAT_TIMEOUT=90s")
	if cfg.HeartbeatChannel != DefaultChannel {
		t.Errorf("heartbeat channel = %q, want default", cfg.HeartbeatChannel)
	}
	for _, tc := range []struct {
		env  []string
		want string
	}{
		{[]string{"HEARTBEAT_TIMEOUT=soon"}, "HEARTBEAT_TIMEOUT"},
		{[]string{"HEARTBEAT_TIMEOUT=5s"}, "at least 10s"},
		{[]string{"HEARTBEAT_TIMEOUT=5m", "HEARTBEAT_CHANNEL=nope"}, `no webhook configured for channel "nope"`},
		{[]string{"HEARTBEAT_CHANNEL=ops"}, "need HEARTBEAT_TIMEOUT"},
		{[]string{"HEARTBEAT_TIMEOUT=5m", "HEARTBEAT_NAME=" + strings.Repeat("x", 101)}, "longer than 100"},
	} {
		_, err := load(t, append([]string{"DISCORD_WEBHOOK_URL=" + hookA}, tc.env...)...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want it to contain %q", tc.env, err, tc.want)
		}
	}
}
