// Package server exposes the HTTP API: the Alertmanager webhook receiver,
// health probes and metrics.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/alertmanager"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/config"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/discord"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/metrics"
	"github.com/jorgecuesta/alertmanager-discord-bridge/internal/render"
)

// Sender delivers one Discord message.
type Sender interface {
	Send(ctx context.Context, webhookURL string, p discord.Payload) error
}

// sendBudget bounds the time spent posting one request's messages so the
// handler answers before the HTTP server's 60s WriteTimeout cuts it off.
const sendBudget = 50 * time.Second

// Server handles HTTP requests.
type Server struct {
	cfg      *config.Config
	renderer *render.Renderer
	sender   Sender
	metrics  *metrics.Metrics
	log      *slog.Logger
	// authDigest is sha256("Bearer <token>"), nil when auth is off.
	authDigest []byte
	// heartbeat receives POST /heartbeat; nil when the dead man's switch is off.
	heartbeat Beater
}

// Beater records one heartbeat.
type Beater interface{ Beat() }

// SetHeartbeat enables POST /heartbeat. Call it before Handler.
func (s *Server) SetHeartbeat(b Beater) { s.heartbeat = b }

// New wires a Server.
func New(cfg *config.Config, r *render.Renderer, s Sender, m *metrics.Metrics, log *slog.Logger) *Server {
	srv := &Server{cfg: cfg, renderer: r, sender: s, metrics: m, log: log}
	if cfg.AuthToken != "" {
		d := sha256.Sum256([]byte("Bearer " + cfg.AuthToken))
		srv.authDigest = d[:]
	}
	return srv
}

// Handler returns the routed HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /alert", func(w http.ResponseWriter, r *http.Request) {
		s.handleAlert(w, r, config.DefaultChannel)
	})
	mux.HandleFunc("POST /alert/{channel}", func(w http.ResponseWriter, r *http.Request) {
		s.handleAlert(w, r, r.PathValue("channel"))
	})
	if s.heartbeat != nil {
		mux.HandleFunc("POST /heartbeat", s.handleHeartbeat)
	}
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("GET /readyz", ok)
	mux.Handle("GET /metrics", s.metrics.Handler())
	return mux
}

func ok(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok\n")
}

func (s *Server) authorized(r *http.Request) bool {
	if s.authDigest == nil {
		return true
	}
	// Hash both sides so the comparison is constant-time regardless of
	// the length of what the client sent.
	got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	return subtle.ConstantTimeCompare(got[:], s.authDigest) == 1
}

func (s *Server) fail(w http.ResponseWriter, code int, result, msg string) {
	s.metrics.Request(result)
	http.Error(w, msg, code)
}

func (s *Server) handleAlert(w http.ResponseWriter, r *http.Request, channel string) {
	log := s.log.With("channel", channel)
	if !s.authorized(r) {
		log.Warn("unauthorized request", "remote", r.RemoteAddr)
		s.fail(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	ch, found := s.cfg.Channels[channel]
	if !found {
		log.Warn("unknown channel")
		s.fail(w, http.StatusNotFound, "unknown_channel", "unknown channel")
		return
	}

	var msg alertmanager.Message
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
	err := dec.Decode(&msg)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("trailing data after JSON object")
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			log.Warn("request body too large", "limit", s.cfg.MaxBodyBytes)
			s.fail(w, http.StatusRequestEntityTooLarge, "bad_request", "request body too large")
			return
		}
		log.Warn("invalid payload", "error", err)
		s.fail(w, http.StatusBadRequest, "bad_request", "invalid Alertmanager payload")
		return
	}

	rendered := s.renderer.Render(msg)
	for _, it := range rendered {
		s.metrics.Alert(it.Level.String())
	}
	chunks := render.Chunk(rendered)
	ctx, cancel := context.WithTimeout(r.Context(), sendBudget)
	defer cancel()
	for i, chunk := range chunks {
		if err := s.sender.Send(ctx, ch.WebhookURL, s.payload(ch, chunk)); err != nil {
			// Alertmanager retries the whole group on a non-2xx, so chunks
			// already sent before this one will be posted again.
			log.Error("discord delivery failed", "error", err, "chunk", i+1, "chunks", len(chunks), "group_key", msg.GroupKey)
			s.fail(w, http.StatusInternalServerError, "discord_error", "discord delivery failed")
			return
		}
	}
	log.Info("alerts delivered", "alerts", len(rendered), "messages", len(chunks), "status", msg.Status, "group_key", msg.GroupKey)
	s.metrics.Request("ok")
	w.WriteHeader(http.StatusNoContent)
}

// handleHeartbeat records a heartbeat. The body (Alertmanager's Watchdog
// group) is read and discarded: any authorized POST counts.
func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.log.Warn("unauthorized heartbeat", "remote", r.RemoteAddr)
		s.metrics.Heartbeat("unauthorized")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if _, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes)); err != nil {
		s.metrics.Heartbeat("bad_request")
		http.Error(w, "request body too large or unreadable", http.StatusBadRequest)
		return
	}
	s.heartbeat.Beat()
	s.metrics.Heartbeat("ok")
	w.WriteHeader(http.StatusNoContent)
}

// payload builds one message. The channel mention is only added when the
// message carries at least one DOWN alert; otherwise nothing may ping.
func (s *Server) payload(ch config.Channel, chunk []render.Rendered) discord.Payload {
	p := discord.Payload{
		Username:        s.cfg.Username,
		AvatarURL:       s.cfg.AvatarURL,
		AllowedMentions: discord.AllowedMentions{Parse: []string{}},
		Embeds:          make([]discord.Embed, 0, len(chunk)),
	}
	down := false
	for _, it := range chunk {
		p.Embeds = append(p.Embeds, it.Embed)
		down = down || it.Level == render.Down
	}
	if down && ch.Mention != "" {
		p.Content = ch.Mention
		p.AllowedMentions = discord.MentionsFor(ch.Mention)
	}
	return p
}
