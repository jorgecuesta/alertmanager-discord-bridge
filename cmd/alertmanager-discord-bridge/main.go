// Command alertmanager-discord-bridge receives Prometheus Alertmanager
// webhooks and posts them to Discord as readable embeds.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/config"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/heartbeat"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/metrics"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/render"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// JSON from the first line, so configuration errors are structured too.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(os.Getenv(config.EnvListenAddr)))
	}
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if err := run(); err != nil {
		slog.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadFromOS()
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)
	if cfg.InsecureWebhookHost {
		log.Warn(config.EnvAllowInsecure + " is set: webhook URLs are not restricted to Discord hosts; use only for tests")
	}

	m := metrics.New(version)
	client := discord.NewClient(cfg.DiscordTimeout, version)
	client.Observe = m.Discord
	r := render.New(cfg.BrokenAlerts, cfg.WhereLabels, time.Now)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	api := server.New(cfg, r, client, m, log)
	if cfg.HeartbeatTimeout > 0 {
		ch := cfg.Channels[cfg.HeartbeatChannel]
		hb := heartbeat.New(heartbeat.Options{
			Timeout: cfg.HeartbeatTimeout, Name: cfg.HeartbeatName,
			Username: cfg.Username, AvatarURL: cfg.AvatarURL, Mention: ch.Mention,
			Send: func(ctx context.Context, p discord.Payload) error {
				sctx, cancel := context.WithTimeout(ctx, 50*time.Second)
				defer cancel()
				return client.Send(sctx, ch.WebhookURL, p)
			},
			Log: log,
		})
		api.SetHeartbeat(hb)
		m.SetHeartbeatState(hb.State)
		go hb.Run(ctx, heartbeat.Interval(cfg.HeartbeatTimeout))
		log.Info("heartbeat watch on", "timeout", cfg.HeartbeatTimeout.String(), "channel", cfg.HeartbeatChannel, "name", cfg.HeartbeatName)
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.ListenAddr, "version", version,
			"channels", cfg.ChannelNames(), "auth", cfg.AuthToken != "")
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// healthcheck GETs /healthz on the local listener and returns an exit code.
// The distroless image has no shell or curl, so Docker's HEALTHCHECK runs
// the binary itself.
func healthcheck(listenAddr string) int {
	if listenAddr == "" {
		listenAddr = ":8080"
	}
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck: invalid "+config.EnvListenAddr+":", err)
		return 1
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: status", resp.StatusCode)
		return 1
	}
	return 0
}
