package bridge

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/store"
)

// StartCleanup runs CleanupOnce every CleanupInterval until ctx ends; Close
// waits for it. Open WebUI doesn't tell a backend when a chat is deleted, so
// idle chats are cleaned up on a TTL instead.
func (s *Server) StartCleanup(ctx context.Context) {
	s.cleanup.Add(1)
	go func() {
		defer s.cleanup.Done()
		s.runCleanup(ctx)
	}()
}

func (s *Server) runCleanup(ctx context.Context) {
	t := time.NewTicker(s.cfg.CleanupInterval)
	defer t.Stop()
	for {
		if _, err := s.CleanupOnce(ctx); err != nil {
			s.log.LogAttrs(ctx, slog.LevelError, "cleanup", slog.String("error", err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CleanupOnce ends every chat idle for longer than the TTL: a final sync to
// the record, then its workspace is deleted and its row tombstoned. Its
// transcripts are deleted only once they are on the record; with the sync
// off they stay on the volume. A chat whose final sync fails is left alone
// and tried again next time. It returns the number of chats cleaned up.
func (s *Server) CleanupOnce(ctx context.Context) (int, error) {
	cutoff := s.now().Add(-s.cfg.TTL)
	idle, err := s.store.Idle(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	return s.cleanupSessions(ctx, idle, cutoff), nil
}

// cleanupSessions cleans up a snapshot of idle sessions. The snapshot goes
// stale while earlier chats sync, so each chat is checked again under its
// lock: a chat that ran a turn since is skipped.
func (s *Server) cleanupSessions(ctx context.Context, idle []store.Session, cutoff time.Time) int {
	n := 0
	for _, snap := range idle {
		key := snap.UserHash + "/" + snap.ChatID
		if ok, _ := s.chats.tryLock(key, lockCleanup); !ok {
			continue // a turn is running
		}
		cur, err := s.store.Current(ctx, snap.UserHash, snap.ChatID)
		if err == nil && cur.SessionID == snap.SessionID && cur.State != store.StateRunning && cur.LastUsed.Before(cutoff) &&
			s.cleanupChat(ctx, cur, cutoff) {
			n++
		}
		s.chats.unlock(key)
	}
	return n
}

func (s *Server) cleanupChat(ctx context.Context, sess store.Session, cutoff time.Time) bool {
	uk, chatID, sessionID, model := sess.UserHash, sess.ChatID, sess.SessionID, sess.Model
	attrs := []slog.Attr{slog.String("user", uk), slog.String("chat_id", chatID), slog.String("session_id", sessionID)}
	synced := false
	if s.cfg.SyncEnabled() {
		if err := s.push(ctx, uk, chatID, sessionID, model); err != nil {
			s.m.cleanups.WithLabelValues("sync_failed").Inc()
			return false
		}
		synced = true
	}
	if err := os.RemoveAll(s.cfg.workdir(uk, chatID)); err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "cleanup workdir", append(attrs, slog.String("error", err.Error()))...)
		s.m.cleanups.WithLabelValues("error").Inc()
		return false
	}
	if synced {
		_ = os.RemoveAll(s.projectDir(uk, chatID))
	}
	if err := s.store.Tombstone(ctx, sessionID, cutoff, s.now()); err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "cleanup tombstone", append(attrs, slog.String("error", err.Error()))...)
		s.m.cleanups.WithLabelValues("error").Inc()
		return false
	}
	s.m.cleanups.WithLabelValues("ok").Inc()
	s.log.LogAttrs(ctx, slog.LevelInfo, "cleaned up", append(attrs, slog.Bool("transcripts_on_record", synced))...)
	return true
}
