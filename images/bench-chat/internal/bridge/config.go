// Package bridge is the bench-chat service: an OpenAI-compatible front for
// Open WebUI that runs one Claude Code session per chat.
package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Model ids on /v1/models.
const (
	ModelOpus   = "bench-opus"
	ModelSonnet = "bench-sonnet"
	ModelTask   = "bench-task"
)

// chatModels maps a chat model to its `claude --model` alias and the name
// the model-switch notice uses.
var chatModels = map[string]struct{ alias, label string }{
	ModelOpus:   {"opus", "Opus"},
	ModelSonnet: {"sonnet", "Sonnet"},
}

// DefaultSystemPrompt is appended to Claude Code's own system prompt for
// every chat turn.
const DefaultSystemPrompt = `You are a bench agent answering in a chat in Open WebUI. Each message in this chat resumes this same session, and your working directory is this chat's own workspace: clone repositories here. You have no Kubernetes access and no Plane access. Deliver code changes as pull requests from a new branch, and never merge one. Nobody can approve a permission prompt mid-turn. Answer in Markdown that reads well in a chat.`

// DefaultAllowedTools match bench-task's (images/bench-cloud/bench-task).
var DefaultAllowedTools = []string{"Bash", "Read", "Edit", "Write", "Glob", "Grep", "WebFetch", "WebSearch", "TodoWrite", "Skill"}

// Config is the bridge's configuration. FromEnv documents every variable.
type Config struct {
	Listen        string
	MetricsListen string

	ClientKeys []string
	JWTSecret  string

	DataDir    string // the PVC: bench-chat.db, chats/, tmp/
	ClaudeHome string // where Claude Code keeps projects/ (transcripts)

	ClaudeBin  string
	ClaudeArgs []string // prepended to every invocation (stub mode)
	ClaudeEnv  []string // added to the CLI's environment

	MaxConcurrent   int
	QueueTimeout    time.Duration
	TurnTimeout     time.Duration
	MaxTurns        int
	KillGrace       time.Duration
	Keepalive       time.Duration
	WriteTimeout    time.Duration // one SSE write to a client that isn't reading
	SyncTimeout     time.Duration // one rsync run
	TTL             time.Duration
	CleanupInterval time.Duration

	AllowedTools []string
	SystemPrompt string

	SyncDest string // rsync destination root, e.g. "hestia-inbox:"; empty = off
	SyncKey  string // ssh key the destination needs; missing file = off
	Rsync    string

	ChatIDHeader string
	JWTHeader    string
}

// Defaults returns the configuration with every default filled in.
func Defaults() Config {
	home, _ := os.UserHomeDir()
	ch := os.Getenv("CLAUDE_CONFIG_DIR")
	if ch == "" {
		ch = filepath.Join(home, ".claude")
	}
	return Config{
		Listen:          ":8080",
		MetricsListen:   ":9090",
		DataDir:         "/data",
		ClaudeHome:      ch,
		ClaudeBin:       "claude",
		MaxConcurrent:   3,
		QueueTimeout:    10 * time.Minute,
		TurnTimeout:     30 * time.Minute,
		MaxTurns:        200,
		KillGrace:       10 * time.Second,
		Keepalive:       15 * time.Second,
		WriteTimeout:    30 * time.Second,
		SyncTimeout:     2 * time.Minute,
		TTL:             30 * 24 * time.Hour,
		CleanupInterval: time.Hour,
		AllowedTools:    DefaultAllowedTools,
		SystemPrompt:    DefaultSystemPrompt,
		Rsync:           "rsync",
		ChatIDHeader:    "X-OpenWebUI-Chat-Id",
		JWTHeader:       "X-OpenWebUI-User-Jwt",
	}
}

// FromEnv reads the configuration from BENCH_CHAT_* variables:
//
//	BENCH_CHAT_LISTEN, BENCH_CHAT_METRICS_LISTEN    :8080, :9090
//	BENCH_CHAT_CLIENT_KEYS[_FILE]                   required; comma-separated
//	BENCH_CHAT_JWT_SECRET[_FILE]                    required; = Open WebUI's FORWARD_USER_INFO_HEADER_JWT_SECRET
//	BENCH_CHAT_DATA_DIR                             /data
//	BENCH_CHAT_CLAUDE_HOME                          $CLAUDE_CONFIG_DIR or ~/.claude
//	BENCH_CHAT_CLAUDE                               claude
//	BENCH_CHAT_STUB                                 1 = replay fixtures instead of running claude
//	BENCH_CHAT_MAX_CONCURRENT                       3
//	BENCH_CHAT_QUEUE_TIMEOUT, BENCH_CHAT_TURN_TIMEOUT  10m, 30m
//	BENCH_CHAT_MAX_TURNS                            200 (claude --max-turns)
//	BENCH_CHAT_KILL_GRACE, BENCH_CHAT_KEEPALIVE     10s, 15s
//	BENCH_CHAT_WRITE_TIMEOUT, BENCH_CHAT_SYNC_TIMEOUT  30s, 2m
//	BENCH_CHAT_TTL, BENCH_CHAT_CLEANUP_INTERVAL     720h, 1h
//	BENCH_CHAT_ALLOWED_TOOLS                        space-separated; bench-task's list
//	BENCH_CHAT_SYSTEM_PROMPT                        appended system prompt
//	BENCH_CHAT_SYNC_DEST, BENCH_CHAT_SYNC_KEY       record sync; off unless both set and the key exists
//	BENCH_CHAT_RSYNC                                rsync
func FromEnv() (Config, error) {
	c := Defaults()
	var errs []error
	str := func(name string, dst *string) {
		if v, ok := os.LookupEnv(name); ok {
			*dst = v
		}
	}
	dur := func(name string, dst *time.Duration) {
		if v := os.Getenv(name); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				errs = append(errs, fmt.Errorf("%s: %q is not a positive duration", name, v))
				return
			}
			*dst = d
		}
	}
	num := func(name string, dst *int) {
		if v := os.Getenv(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				errs = append(errs, fmt.Errorf("%s: %q is not a positive integer", name, v))
				return
			}
			*dst = n
		}
	}
	secret := func(name string) string {
		if f := os.Getenv(name + "_FILE"); f != "" {
			b, err := os.ReadFile(f)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s_FILE: %w", name, err))
				return ""
			}
			return strings.TrimSpace(string(b))
		}
		return strings.TrimSpace(os.Getenv(name))
	}

	str("BENCH_CHAT_LISTEN", &c.Listen)
	str("BENCH_CHAT_METRICS_LISTEN", &c.MetricsListen)
	str("BENCH_CHAT_DATA_DIR", &c.DataDir)
	str("BENCH_CHAT_CLAUDE_HOME", &c.ClaudeHome)
	str("BENCH_CHAT_CLAUDE", &c.ClaudeBin)
	str("BENCH_CHAT_SYSTEM_PROMPT", &c.SystemPrompt)
	str("BENCH_CHAT_SYNC_DEST", &c.SyncDest)
	str("BENCH_CHAT_SYNC_KEY", &c.SyncKey)
	str("BENCH_CHAT_RSYNC", &c.Rsync)
	num("BENCH_CHAT_MAX_CONCURRENT", &c.MaxConcurrent)
	num("BENCH_CHAT_MAX_TURNS", &c.MaxTurns)
	dur("BENCH_CHAT_QUEUE_TIMEOUT", &c.QueueTimeout)
	dur("BENCH_CHAT_TURN_TIMEOUT", &c.TurnTimeout)
	dur("BENCH_CHAT_KILL_GRACE", &c.KillGrace)
	dur("BENCH_CHAT_KEEPALIVE", &c.Keepalive)
	dur("BENCH_CHAT_WRITE_TIMEOUT", &c.WriteTimeout)
	dur("BENCH_CHAT_SYNC_TIMEOUT", &c.SyncTimeout)
	dur("BENCH_CHAT_TTL", &c.TTL)
	dur("BENCH_CHAT_CLEANUP_INTERVAL", &c.CleanupInterval)
	if v := os.Getenv("BENCH_CHAT_ALLOWED_TOOLS"); v != "" {
		c.AllowedTools = strings.Fields(v)
	}
	for _, k := range strings.Split(secret("BENCH_CHAT_CLIENT_KEYS"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			c.ClientKeys = append(c.ClientKeys, k)
		}
	}
	c.JWTSecret = secret("BENCH_CHAT_JWT_SECRET")
	if os.Getenv("BENCH_CHAT_STUB") == "1" {
		self, err := os.Executable()
		if err != nil {
			errs = append(errs, fmt.Errorf("stub mode: %w", err))
		}
		c.ClaudeBin, c.ClaudeArgs = self, []string{"stub-claude"}
	}
	if len(c.ClientKeys) == 0 {
		errs = append(errs, errors.New("BENCH_CHAT_CLIENT_KEYS is required"))
	}
	if c.JWTSecret == "" {
		errs = append(errs, errors.New("BENCH_CHAT_JWT_SECRET is required"))
	}
	return c, errors.Join(errs...)
}

// SyncEnabled reports whether the record sync to hestia is on: a destination
// is configured and its key is present.
func (c Config) SyncEnabled() bool {
	if c.SyncDest == "" || c.SyncKey == "" {
		return false
	}
	st, err := os.Stat(c.SyncKey)
	return err == nil && !st.IsDir()
}
