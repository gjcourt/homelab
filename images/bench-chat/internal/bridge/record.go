package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/claudestream"
)

// The record: each chat's transcripts are copied to
// <SyncDest>chats/<user-hash>/<chat-id>/ (hestia-inbox:, rrsync-confined to
// agent-inbox) after every turn, beside a meta.json naming the session. If
// the volume is lost, a chat's next message restores its session from there.

type recordMeta struct {
	SessionID string    `json:"session_id"`
	Model     string    `json:"model"`
	UserHash  string    `json:"user"`
	ChatID    string    `json:"chat_id"`
	SyncedAt  time.Time `json:"synced_at"`
}

func (s *Server) projectDir(uk, chatID string) string {
	return claudestream.ProjectDir(s.cfg.ClaudeHome, s.cfg.workdir(uk, chatID))
}

func (s *Server) remote(path string) string {
	d := s.cfg.SyncDest
	if !strings.HasSuffix(d, ":") && !strings.HasSuffix(d, "/") {
		d += "/"
	}
	return d + path
}

// rsyncSSH bounds a stuck connection to hestia: no prompts, a connect
// timeout, and keep-alives that notice a dead peer.
const rsyncSSH = "ssh -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=3"

// rsync runs one rsync with a hard deadline. It runs in its own process
// group, and the deadline kills the whole group: killing rsync alone leaves
// its ssh child holding the output pipe, and the call (and syncMu) would
// hang forever.
func (s *Server) rsync(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.SyncTimeout)
	defer cancel()
	args = append([]string{"--timeout=60", "-e", rsyncSSH}, args...)
	cmd := exec.CommandContext(ctx, s.cfg.Rsync, args...)
	cmd.Env = s.childEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return errors.New(strings.TrimSpace(err.Error() + ": " + lastLine(string(out))))
	}
	return nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// push copies a chat's transcripts and meta.json to the record. The staging
// tree mirrors the remote layout, so one `rsync -a <stage>/chats <dest>`
// creates every directory without --mkpath (which rrsync may refuse).
func (s *Server) push(ctx context.Context, uk, chatID, sessionID, model string) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	err := s.pushLocked(ctx, uk, chatID, sessionID, model)
	result := "ok"
	if err != nil {
		result = "error"
		s.log.LogAttrs(ctx, slog.LevelWarn, "record sync", slog.String("user", uk), slog.String("chat_id", chatID), slog.String("error", err.Error()))
	}
	s.m.syncs.WithLabelValues("push", result).Inc()
	return err
}

func (s *Server) pushLocked(ctx context.Context, uk, chatID, sessionID, model string) error {
	stage, err := os.MkdirTemp(s.cfg.tmpDir(), "sync-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	dir := filepath.Join(stage, "chats", uk, chatID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(s.projectDir(uk, chatID)); err == nil {
		// --copy-dirlinks sends the linked directory's contents.
		if err := os.Symlink(s.projectDir(uk, chatID), filepath.Join(dir, "transcripts")); err != nil {
			return err
		}
	}
	meta, _ := json.MarshalIndent(recordMeta{SessionID: sessionID, Model: model, UserHash: uk, ChatID: chatID, SyncedAt: s.now().UTC()}, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		return err
	}
	return s.rsync(ctx, "-a", "--copy-dirlinks", filepath.Join(stage, "chats"), s.cfg.SyncDest)
}

// restore fetches a chat's record and puts its transcripts back where Claude
// Code looks for them. It reports the session to resume.
func (s *Server) restore(ctx context.Context, uk, chatID string) (sessionID, model string, ok bool) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	result := "miss"
	defer func() { s.m.syncs.WithLabelValues("restore", result).Inc() }()
	stage, err := os.MkdirTemp(s.cfg.tmpDir(), "restore-")
	if err != nil {
		return "", "", false
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := s.rsync(ctx, "-a", s.remote("chats/"+uk+"/"+chatID+"/"), stage+"/"); err != nil {
		return "", "", false // usually: nothing recorded for this chat
	}
	b, err := os.ReadFile(filepath.Join(stage, "meta.json"))
	if err != nil {
		return "", "", false
	}
	var m recordMeta
	if json.Unmarshal(b, &m) != nil || chatModels[m.Model].alias == "" || !uuidPattern(m.SessionID) {
		result = "error"
		return "", "", false
	}
	if _, err := os.Stat(filepath.Join(stage, "transcripts", m.SessionID+".jsonl")); err != nil {
		result = "error"
		return "", "", false
	}
	pd := s.projectDir(uk, chatID)
	if err := os.MkdirAll(pd, 0o700); err != nil {
		result = "error"
		return "", "", false
	}
	if err := s.rsync(ctx, "-a", filepath.Join(stage, "transcripts")+"/", pd+"/"); err != nil {
		result = "error"
		return "", "", false
	}
	result = "ok"
	s.log.LogAttrs(ctx, slog.LevelInfo, "restored", slog.String("user", uk), slog.String("chat_id", chatID), slog.String("session_id", m.SessionID))
	return m.SessionID, m.Model, true
}

func uuidPattern(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdef", c) {
				return false
			}
		}
	}
	return true
}
