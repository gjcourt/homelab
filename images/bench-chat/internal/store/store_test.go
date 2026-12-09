package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "map.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	t0 := time.Unix(1_800_000_000, 0)

	if _, err := s.Current(ctx, "u", "c"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty map: %v", err)
	}
	a := Session{SessionID: "s1", UserHash: "u", ChatID: "c", Model: "bench-sonnet", TurnHashes: []string{"h1"}}
	if err := s.Start(ctx, a, t0); err != nil {
		t.Fatal(err)
	}
	cur, err := s.Current(ctx, "u", "c")
	if err != nil || cur.SessionID != "s1" || cur.State != StateRunning || len(cur.TurnHashes) != 1 {
		t.Fatalf("after start: %+v %v", cur, err)
	}
	// Another user's chat with the same id is a different key.
	if _, err := s.Current(ctx, "other", "c"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user sees the session: %v", err)
	}
	if err := s.Finish(ctx, "s1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.Resume(ctx, "s1", []string{"h1", "h2"}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.MarkInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("MarkInterrupted = %d, %v", n, err)
	}
	cur, _ = s.Current(ctx, "u", "c")
	if cur.State != StateInterrupted || len(cur.TurnHashes) != 2 {
		t.Fatalf("after interrupt: %+v", cur)
	}

	// A divergence: a new session supersedes the old, which is kept.
	b := Session{SessionID: "s2", UserHash: "u", ChatID: "c", Model: "bench-sonnet", TurnHashes: []string{"x"}}
	if err := s.Start(ctx, b, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	hist, err := s.History(ctx, "u", "c")
	if err != nil || len(hist) != 2 || hist[0].State != StateSuperseded || hist[1].State != StateRunning {
		t.Fatalf("history: %+v %v", hist, err)
	}
	_ = s.Finish(ctx, "s2", t0.Add(4*time.Minute))

	idle, err := s.Idle(ctx, t0.Add(5*time.Minute))
	if err != nil || len(idle) != 1 || idle[0].SessionID != "s2" {
		t.Fatalf("idle: %+v %v", idle, err)
	}
	// Used at t0+4m: a cutoff at or before that must not tombstone it (a
	// turn ran after cleanup's snapshot).
	if err := s.Tombstone(ctx, "s2", t0.Add(4*time.Minute), t0.Add(6*time.Minute)); err == nil {
		t.Fatal("tombstoned a session used after the cutoff")
	}
	if err := s.Tombstone(ctx, "s2", t0.Add(5*time.Minute), t0.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(ctx, "u", "c"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tombstoned chat still current: %v", err)
	}
	if ok, _ := s.HasHistory(ctx, "u", "c"); !ok {
		t.Fatal("history lost")
	}
	if err := s.Finish(ctx, "s2", t0); err == nil {
		t.Fatal("finishing a tombstoned session must fail")
	}
}

func TestReopenKeepsRows(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "map.db")
	s, err := Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Start(ctx, Session{SessionID: "s1", UserHash: "u", ChatID: "c", Model: "m"}, time.Now())
	_ = s.Close()
	s, err = Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Current(ctx, "u", "c"); err != nil {
		t.Fatal(err)
	}
}
