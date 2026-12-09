// Package config loads and validates the bridge configuration from
// environment variables. Validation happens once at start-up so that a
// misconfigured bridge fails fast instead of dropping alerts later.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Environment variable names.
const (
	EnvWebhookURL       = "DISCORD_WEBHOOK_URL"
	EnvMention          = "DISCORD_MENTION"
	EnvUsername         = "DISCORD_USERNAME"
	EnvAvatarURL        = "DISCORD_AVATAR_URL"
	EnvAllowInsecure    = "ALLOW_INSECURE_WEBHOOK_HOST"
	EnvBrokenAlerts     = "BROKEN_ALERTS"
	EnvBrokenAlertsXtra = "BROKEN_ALERTS_EXTRA"
	EnvWhereLabels      = "WHERE_LABELS"
	EnvAuthToken        = "AUTH_TOKEN"
	EnvAuthTokenFile    = "AUTH_TOKEN_FILE"
	EnvListenAddr       = "LISTEN_ADDR"
	EnvMaxBodyBytes     = "MAX_BODY_BYTES"
	EnvDiscordTimeout   = "DISCORD_TIMEOUT"
	EnvLogLevel         = "LOG_LEVEL"
	EnvHBTimeout        = "HEARTBEAT_TIMEOUT"
	EnvHBChannel        = "HEARTBEAT_CHANNEL"
	EnvHBName           = "HEARTBEAT_NAME"
)

// DefaultChannel is the key of the channel served at POST /alert.
const DefaultChannel = ""

// maxContentRunes is Discord's limit for the message content field.
const maxContentRunes = 2000

// DefaultBrokenAlerts lists kube-prometheus rules that mean "something is
// broken" even though upstream labels them severity=warning.
var DefaultBrokenAlerts = []string{
	"KubePodCrashLooping",
	"KubePodNotReady",
	"KubeContainerWaiting",
	"KubeDeploymentReplicasMismatch",
	"KubeDeploymentRolloutStuck",
	"KubeStatefulSetReplicasMismatch",
	"KubeStatefulSetUpdateNotRolledOut",
	"KubeDaemonSetRolloutStuck",
	"KubeDaemonSetNotScheduled",
	"KubeJobFailed",
	"KubeNodeNotReady",
	"KubeNodeUnreachable",
	"TargetDown",
	"KubePersistentVolumeErrors",
}

// DefaultWhereLabels are the labels shown as inline "where" fields.
var DefaultWhereLabels = []string{"namespace", "node"}

// allowedWebhookHosts are the only hosts a webhook URL may point at unless
// ALLOW_INSECURE_WEBHOOK_HOST is set. This keeps the bridge from being used
// to reach arbitrary (internal) hosts through a misconfigured variable.
var allowedWebhookHosts = map[string]bool{
	"discord.com":        true,
	"discordapp.com":     true,
	"canary.discord.com": true,
	"ptb.discord.com":    true,
}

var channelSuffix = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_]*$`)

// Channel is one Discord destination.
type Channel struct {
	// Name is the path segment the channel is served at ("" = default).
	Name string
	// WebhookURL is secret: never log it.
	WebhookURL string
	// Mention is put in the message content when a message contains a
	// DOWN embed. Empty means no mention.
	Mention string
}

// Config is the validated bridge configuration.
type Config struct {
	Channels       map[string]Channel
	Username       string
	AvatarURL      string
	BrokenAlerts   map[string]bool
	WhereLabels    []string
	AuthToken      string // secret: never log it
	ListenAddr     string
	MaxBodyBytes   int64
	DiscordTimeout time.Duration
	LogLevel       slog.Level
	// InsecureWebhookHost reports that webhook host validation is disabled.
	InsecureWebhookHost bool
	// HeartbeatTimeout enables the dead man's switch when > 0: the bridge
	// posts to HeartbeatChannel when POST /heartbeat stays silent this long.
	HeartbeatTimeout time.Duration
	HeartbeatChannel string
	HeartbeatName    string
}

// ChannelNames returns the configured channel names, sorted.
func (c *Config) ChannelNames() []string {
	names := make([]string, 0, len(c.Channels))
	for n := range c.Channels {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Load builds a Config from environ (as returned by os.Environ). readFile
// reads AUTH_TOKEN_FILE; pass os.ReadFile in production.
func Load(environ []string, readFile func(string) ([]byte, error)) (*Config, error) {
	env := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			env[k] = v
		}
	}
	get := func(k string) string { return strings.TrimSpace(env[k]) }

	cfg := &Config{
		Channels:   map[string]Channel{},
		Username:   "Alertmanager",
		ListenAddr: ":8080",
		// 1 MiB is far above any realistic Alertmanager group.
		MaxBodyBytes:   1 << 20,
		DiscordTimeout: 10 * time.Second,
		LogLevel:       slog.LevelInfo,
	}
	var errs []error

	if v := get(EnvAllowInsecure); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %q is not a boolean", EnvAllowInsecure, v))
		}
		cfg.InsecureWebhookHost = b
	}

	// Channels.
	mentions := map[string]string{}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys) // stable error order
	for _, k := range keys {
		switch {
		case k == EnvWebhookURL:
			cfg.addChannel(DefaultChannel, k, get(k), &errs)
		case strings.HasPrefix(k, EnvWebhookURL+"_"):
			suffix := strings.TrimPrefix(k, EnvWebhookURL+"_")
			if !channelSuffix.MatchString(suffix) {
				errs = append(errs, fmt.Errorf("%s: channel suffix must match [A-Z0-9_]+", k))
				continue
			}
			cfg.addChannel(channelName(suffix), k, get(k), &errs)
		case k == EnvMention:
			mentions[DefaultChannel] = get(k)
		case strings.HasPrefix(k, EnvMention+"_"):
			suffix := strings.TrimPrefix(k, EnvMention+"_")
			if !channelSuffix.MatchString(suffix) {
				errs = append(errs, fmt.Errorf("%s: channel suffix must match [A-Z0-9_]+", k))
				continue
			}
			mentions[channelName(suffix)] = get(k)
		}
	}
	if len(cfg.Channels) == 0 {
		errs = append(errs, fmt.Errorf("no Discord webhook configured: set %s or %s_<NAME>", EnvWebhookURL, EnvWebhookURL))
	}
	for name, m := range mentions {
		ch, ok := cfg.Channels[name]
		if !ok {
			errs = append(errs, fmt.Errorf("%s: no webhook configured for channel %q", mentionVar(name), name))
			continue
		}
		if len([]rune(m)) > maxContentRunes {
			errs = append(errs, fmt.Errorf("%s: longer than %d characters", mentionVar(name), maxContentRunes))
			continue
		}
		ch.Mention = m
		cfg.Channels[name] = ch
	}

	if v := get(EnvUsername); v != "" {
		cfg.Username = v
	}
	if v := get(EnvAvatarURL); v != "" {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s: must be an absolute http(s) URL", EnvAvatarURL))
		}
		cfg.AvatarURL = v
	}

	// Broken set.
	broken := DefaultBrokenAlerts
	if _, ok := env[EnvBrokenAlerts]; ok {
		broken = splitList(get(EnvBrokenAlerts))
	}
	cfg.BrokenAlerts = map[string]bool{}
	for _, a := range append(append([]string{}, broken...), splitList(get(EnvBrokenAlertsXtra))...) {
		cfg.BrokenAlerts[a] = true
	}

	cfg.WhereLabels = DefaultWhereLabels
	if _, ok := env[EnvWhereLabels]; ok {
		cfg.WhereLabels = splitList(get(EnvWhereLabels))
	}

	// Auth.
	token, tokenFile := get(EnvAuthToken), get(EnvAuthTokenFile)
	switch {
	case token != "" && tokenFile != "":
		errs = append(errs, fmt.Errorf("%s and %s are mutually exclusive", EnvAuthToken, EnvAuthTokenFile))
	case tokenFile != "":
		b, err := readFile(tokenFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", EnvAuthTokenFile, err))
		} else if t := strings.TrimSpace(string(b)); t == "" {
			errs = append(errs, fmt.Errorf("%s: file is empty", EnvAuthTokenFile))
		} else {
			cfg.AuthToken = t
		}
	default:
		cfg.AuthToken = token
	}

	if v := get(EnvListenAddr); v != "" {
		if _, _, err := net.SplitHostPort(v); err != nil {
			errs = append(errs, fmt.Errorf("%s: %q is not host:port (e.g. :8080)", EnvListenAddr, v))
		}
		cfg.ListenAddr = v
	}
	if v := get(EnvMaxBodyBytes); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Errorf("%s: %q is not a positive integer", EnvMaxBodyBytes, v))
		}
		cfg.MaxBodyBytes = n
	}
	if v := get(EnvDiscordTimeout); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s: %q is not a positive duration (e.g. 10s)", EnvDiscordTimeout, v))
		}
		cfg.DiscordTimeout = d
	}
	if v := get(EnvLogLevel); v != "" {
		if err := cfg.LogLevel.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %q is not one of debug, info, warn, error", EnvLogLevel, v))
		}
	}

	cfg.loadHeartbeat(get, &errs)

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return cfg, nil
}

// maxHeartbeatName keeps the watcher name short enough for an embed title.
const maxHeartbeatName = 100

func (c *Config) loadHeartbeat(get func(string) string, errs *[]error) {
	timeout, channel, name := get(EnvHBTimeout), get(EnvHBChannel), get(EnvHBName)
	if timeout == "" {
		if channel != "" || name != "" {
			*errs = append(*errs, fmt.Errorf("%s and %s need %s", EnvHBChannel, EnvHBName, EnvHBTimeout))
		}
		return
	}
	d, err := time.ParseDuration(timeout)
	if err != nil || d < 10*time.Second {
		*errs = append(*errs, fmt.Errorf("%s: %q is not a duration of at least 10s (e.g. 5m)", EnvHBTimeout, timeout))
		return
	}
	c.HeartbeatTimeout = d
	c.HeartbeatChannel = channelName(strings.ToUpper(strings.ReplaceAll(channel, "-", "_")))
	if channel == "" {
		c.HeartbeatChannel = DefaultChannel
	}
	if _, ok := c.Channels[c.HeartbeatChannel]; !ok && len(c.Channels) > 0 {
		*errs = append(*errs, fmt.Errorf("%s: no webhook configured for channel %q", EnvHBChannel, channel))
	}
	if len([]rune(name)) > maxHeartbeatName {
		*errs = append(*errs, fmt.Errorf("%s: longer than %d characters", EnvHBName, maxHeartbeatName))
	}
	c.HeartbeatName = name
}

// LoadFromOS is Load with the process environment.
func LoadFromOS() (*Config, error) { return Load(os.Environ(), os.ReadFile) }

func (c *Config) addChannel(name, envVar, raw string, errs *[]error) {
	if raw == "" {
		*errs = append(*errs, fmt.Errorf("%s: empty webhook URL", envVar))
		return
	}
	if err := ValidateWebhookURL(raw, c.InsecureWebhookHost); err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", envVar, err))
		return
	}
	c.Channels[name] = Channel{Name: name, WebhookURL: raw}
}

// ValidateWebhookURL checks that raw is a Discord webhook URL. The returned
// error never contains the URL itself, because it embeds the webhook token.
func ValidateWebhookURL(raw string, insecure bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("webhook URL is not a valid URL")
	}
	if insecure {
		if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return errors.New("webhook URL must be an absolute http(s) URL")
		}
		return nil
	}
	if u.Scheme != "https" {
		return errors.New("webhook URL must use https")
	}
	if u.User != nil || u.Port() != "" || !allowedWebhookHosts[strings.ToLower(u.Hostname())] {
		return errors.New("webhook URL host must be discord.com, discordapp.com, canary.discord.com or ptb.discord.com")
	}
	if !strings.HasPrefix(u.Path, "/api/webhooks/") {
		return errors.New("webhook URL path must start with /api/webhooks/")
	}
	return nil
}

// channelName maps an env suffix to the URL path segment: ML_DEMO -> ml-demo.
func channelName(suffix string) string {
	return strings.ReplaceAll(strings.ToLower(suffix), "_", "-")
}

func mentionVar(channel string) string {
	if channel == DefaultChannel {
		return EnvMention
	}
	return EnvMention + "_" + strings.ToUpper(strings.ReplaceAll(channel, "-", "_"))
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
