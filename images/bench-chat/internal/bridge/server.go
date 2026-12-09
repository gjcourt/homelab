package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/auth"
	"github.com/gjcourt/homelab/images/bench-chat/internal/store"
)

var (
	errClientGone = errors.New("client gone")
	errTurnCap    = errors.New("turn cap")
)

// Server is the bridge.
type Server struct {
	cfg   Config
	store *store.Store
	auth  *auth.Verifier
	lim   *limiter
	chats chatLocks
	m     *metrics
	log   *slog.Logger
	now   func() time.Time

	turns   sync.WaitGroup // running handlers, for shutdown
	bg      sync.WaitGroup // record syncs
	cleanup sync.WaitGroup // the cleanup loop
	syncMu  sync.Mutex
}

// New opens the session map and marks turns a previous process left running
// as interrupted.
func New(ctx context.Context, cfg Config, log *slog.Logger) (*Server, error) {
	for _, d := range []string{cfg.chatsDir(), cfg.tmpDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	// Claude Code names a session's transcript directory after the real
	// path of its cwd, so every path here must be the real one.
	real, err := filepath.EvalSymlinks(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	cfg.DataDir = real
	st, err := store.Open(ctx, filepath.Join(cfg.DataDir, "bench-chat.db"))
	if err != nil {
		return nil, err
	}
	n, err := st.MarkInterrupted(ctx)
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	lim := newLimiter(cfg.MaxConcurrent)
	s := &Server{cfg: cfg, store: st, auth: auth.NewVerifier(cfg.ClientKeys, cfg.JWTSecret), lim: lim,
		m: newMetrics(lim), log: log, now: time.Now}
	log.LogAttrs(ctx, slog.LevelInfo, "start", slog.Int64("interrupted_turns", n),
		slog.Bool("record_sync", cfg.SyncEnabled()), slog.Int("max_concurrent", cfg.MaxConcurrent),
		slog.Duration("turn_timeout", cfg.TurnTimeout), slog.Duration("ttl", cfg.TTL))
	return s, nil
}

func (c Config) chatsDir() string { return filepath.Join(c.DataDir, "chats") }
func (c Config) tmpDir() string   { return filepath.Join(c.DataDir, "tmp") }

func (c Config) workdir(userHash, chatID string) string {
	return filepath.Join(c.chatsDir(), userHash, chatID)
}

// Close waits for running turns, record syncs and the cleanup loop (stop it
// by cancelling its context first), then closes the map.
func (s *Server) Close() error {
	s.turns.Wait()
	s.cleanup.Wait()
	s.bg.Wait()
	return s.store.Close()
}

// Handler is the API: /v1/models, /v1/chat/completions (also without the
// /v1 prefix), /readyz and /healthz.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, p := range []string{"/v1", ""} {
		mux.HandleFunc("GET "+p+"/models", s.models)
		mux.HandleFunc("POST "+p+"/chat/completions", s.completions)
	}
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	return mux
}

// MetricsHandler serves Prometheus metrics.
func (s *Server) MetricsHandler() http.Handler { return s.m.handler() }

func writeError(w http.ResponseWriter, code int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg, "type": typ}})
}

// models lists the chat models and the task decoy. It needs only the client
// key: Open WebUI also refreshes the model list without a user (no JWT).
func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	if !s.auth.ClientKey(r.Header.Get("Authorization")) {
		s.m.authFailures.WithLabelValues("client_key").Inc()
		writeError(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	created := int64(1765152000) // 2025-12-08; fixed so the list never changes
	data := []map[string]any{
		{"id": ModelOpus, "object": "model", "created": created, "owned_by": "bench-chat", "name": "Bench agent (Opus)"},
		{"id": ModelSonnet, "object": "model", "created": created, "owned_by": "bench-chat", "name": "Bench agent (Sonnet)"},
		{"id": ModelTask, "object": "model", "created": created, "owned_by": "bench-chat", "name": "Background tasks (no agent)"},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

// ready fails when the data volume can't be written (a read-only iSCSI
// remount) or the map doesn't answer.
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	p := filepath.Join(s.cfg.tmpDir(), ".ready-probe")
	if err := os.WriteFile(p, []byte(s.now().UTC().Format(time.RFC3339)), 0o600); err != nil {
		http.Error(w, "data volume not writable", http.StatusServiceUnavailable)
		return
	}
	if err := s.store.Ping(r.Context()); err != nil {
		http.Error(w, "session map unavailable", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

const maxBody = 32 << 20

func (s *Server) completions(w http.ResponseWriter, r *http.Request) {
	if !s.auth.ClientKey(r.Header.Get("Authorization")) {
		s.m.authFailures.WithLabelValues("client_key").Inc()
		writeError(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	user, err := s.auth.Verify(r.Header.Get(s.cfg.JWTHeader))
	if err != nil {
		s.m.authFailures.WithLabelValues("jwt_" + strings.ReplaceAll(err.Error(), " ", "_")).Inc()
		writeError(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	var req completionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "request body is not a chat completion request")
		return
	}
	switch req.Model {
	case ModelTask:
		s.task(w, req)
		return
	case ModelOpus, ModelSonnet:
	default:
		writeError(w, http.StatusNotFound, "model_not_found", fmt.Sprintf("unknown model %q", req.Model))
		return
	}
	// A non-streamed request is a background task that missed the decoy. It
	// must never wake an agent.
	if !req.Stream {
		s.m.refused.WithLabelValues("not_streamed").Inc()
		writeError(w, http.StatusBadRequest, "invalid_request_error",
			"bench chat models answer streamed requests only; background tasks go to bench-task")
		return
	}
	s.turns.Add(1)
	defer s.turns.Done()
	s.turn(w, r, user, req)
}

// task answers the bench-task decoy locally: a valid, empty JSON object that
// every Open WebUI task parser accepts. No agent runs.
func (s *Server) task(w http.ResponseWriter, req completionRequest) {
	s.m.tasks.Inc()
	const content = "{}"
	id := "chatcmpl-" + randomHex(12)
	if req.Stream {
		out := newSSE(w, id, ModelTask, s.now(), s.cfg.WriteTimeout, nil)
		_ = out.begin()
		_ = out.Content(content)
		out.finish(&wireUsage{})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": id, "object": "chat.completion", "created": s.now().Unix(), "model": ModelTask,
		"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}},
		"usage":   wireUsage{},
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func fmtDuration(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return d.String()
}
