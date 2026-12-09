package bridge

import (
	"context"
	"log/slog"
	"os"
	"time"
)

// RunCleanup runs CleanupOnce every CleanupInterval until ctx ends. Open
// WebUI doesn't tell a backend when a chat is deleted, so idle chats are
// cleaned up on a TTL instead.
func (s *Server) RunCleanup(ctx context.Context) {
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
	idle, err := s.store.Idle(ctx, s.now().Add(-s.cfg.TTL))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, sess := range idle {
		key := sess.UserHash + "/" + sess.ChatID
		if !s.chats.tryLock(key) {
			continue // a turn just started
		}
		ok := s.cleanupChat(ctx, sess.UserHash, sess.ChatID, sess.SessionID, sess.Model)
		s.chats.unlock(key)
		if ok {
			n++
		}
	}
	return n, nil
}

func (s *Server) cleanupChat(ctx context.Context, uk, chatID, sessionID, model string) bool {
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
	if err := s.store.Tombstone(ctx, sessionID, s.now()); err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "cleanup tombstone", append(attrs, slog.String("error", err.Error()))...)
		s.m.cleanups.WithLabelValues("error").Inc()
		return false
	}
	s.m.cleanups.WithLabelValues("ok").Inc()
	s.log.LogAttrs(ctx, slog.LevelInfo, "cleaned up", append(attrs, slog.Bool("transcripts_on_record", synced))...)
	return true
}
