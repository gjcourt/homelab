// Package store is the session map: one row per Claude Code session, keyed so
// that each (user, chat) has at most one current session. Superseded and
// tombstoned rows are kept as the record of what a chat ran.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver: the binary stays CGO-free
)

// Session states. Idle, Running and Interrupted are "current"; at most one
// current row exists per (user, chat).
const (
	StateIdle        = "idle"
	StateRunning     = "running"
	StateInterrupted = "interrupted"
	StateSuperseded  = "superseded"
	StateTombstoned  = "tombstoned"
)

// ErrNotFound means the chat has no current session.
var ErrNotFound = errors.New("no current session")

// Session is one row of the map.
type Session struct {
	SessionID  string
	UserHash   string
	ChatID     string
	Model      string
	Created    time.Time
	LastUsed   time.Time
	TurnHashes []string // hashes of the user messages the session has seen, in order
	State      string
}

// Store wraps the SQLite database.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
  session_id  TEXT PRIMARY KEY,
  user_hash   TEXT NOT NULL,
  chat_id     TEXT NOT NULL,
  model       TEXT NOT NULL,
  created_at  INTEGER NOT NULL,
  last_used   INTEGER NOT NULL,
  turn_hashes TEXT NOT NULL DEFAULT '[]',
  turn_count  INTEGER NOT NULL DEFAULT 0,
  state       TEXT NOT NULL,
  ended_at    INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS sessions_current
  ON sessions(user_hash, chat_id) WHERE state IN ('idle', 'running', 'interrupted');
CREATE INDEX IF NOT EXISTS sessions_chat ON sessions(user_hash, chat_id);
`

// Open opens (creating if needed) the database at path.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	// One connection: every write is serialized, and SQLite never sees two
	// writers from this process.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks the database answers.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

const cols = "session_id, user_hash, chat_id, model, created_at, last_used, turn_hashes, state"

func scan(row interface{ Scan(...any) error }) (Session, error) {
	var (
		s             Session
		created, used int64
		hashes        string
	)
	if err := row.Scan(&s.SessionID, &s.UserHash, &s.ChatID, &s.Model, &created, &used, &hashes, &s.State); err != nil {
		return Session{}, err
	}
	s.Created, s.LastUsed = time.Unix(created, 0), time.Unix(used, 0)
	if err := json.Unmarshal([]byte(hashes), &s.TurnHashes); err != nil {
		return Session{}, fmt.Errorf("turn_hashes: %w", err)
	}
	return s, nil
}

// Current returns the chat's current session, or ErrNotFound.
func (s *Store) Current(ctx context.Context, userHash, chatID string) (Session, error) {
	row := s.db.QueryRowContext(ctx, "SELECT "+cols+" FROM sessions WHERE user_hash = ? AND chat_id = ? AND state IN ('idle','running','interrupted')", userHash, chatID)
	sess, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	return sess, err
}

// History returns every row for a chat, oldest first.
func (s *Store) History(ctx context.Context, userHash, chatID string) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols+" FROM sessions WHERE user_hash = ? AND chat_id = ? ORDER BY created_at, rowid", userHash, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		sess, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// Start makes sess the chat's current session, marking it running with the
// given turn hashes. Any previous current row for the chat is superseded in
// the same transaction, so there is never a moment with two.
func (s *Store) Start(ctx context.Context, sess Session, now time.Time) error {
	hashes, err := json.Marshal(sess.TurnHashes)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET state = ?, ended_at = ? WHERE user_hash = ? AND chat_id = ? AND state IN ('idle','running','interrupted')",
		StateSuperseded, now.Unix(), sess.UserHash, sess.ChatID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO sessions (session_id, user_hash, chat_id, model, created_at, last_used, turn_hashes, turn_count, state) VALUES (?,?,?,?,?,?,?,?,?)",
		sess.SessionID, sess.UserHash, sess.ChatID, sess.Model, now.Unix(), now.Unix(), string(hashes), len(sess.TurnHashes), StateRunning); err != nil {
		return err
	}
	return tx.Commit()
}

// Resume marks an existing current session running with its new turn hashes.
// The hashes are written before the turn runs, so a turn cut short by a
// restart still counts as seen and the next message resumes rather than
// diverging.
func (s *Store) Resume(ctx context.Context, sessionID string, hashes []string, now time.Time) error {
	b, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	return s.exec1(ctx, "UPDATE sessions SET state = ?, turn_hashes = ?, turn_count = ?, last_used = ? WHERE session_id = ? AND state IN ('idle','running','interrupted')",
		StateRunning, string(b), len(hashes), now.Unix(), sessionID)
}

// Finish marks a running session idle after its turn.
func (s *Store) Finish(ctx context.Context, sessionID string, now time.Time) error {
	return s.exec1(ctx, "UPDATE sessions SET state = ?, last_used = ? WHERE session_id = ? AND state = ?", StateIdle, now.Unix(), sessionID, StateRunning)
}

// MarkInterrupted flips every running row to interrupted. Called once at
// startup: no turn survives a restart of the bridge.
func (s *Store) MarkInterrupted(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE sessions SET state = ? WHERE state = ?", StateInterrupted, StateRunning)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Idle returns current, non-running sessions last used before cutoff.
func (s *Store) Idle(ctx context.Context, cutoff time.Time) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols+" FROM sessions WHERE state IN ('idle','interrupted') AND last_used < ?", cutoff.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		sess, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// Tombstone ends a current session after TTL cleanup, only if it is still
// idle and was last used before cutoff.
func (s *Store) Tombstone(ctx context.Context, sessionID string, cutoff, now time.Time) error {
	return s.exec1(ctx, "UPDATE sessions SET state = ?, ended_at = ? WHERE session_id = ? AND state IN ('idle','interrupted') AND last_used < ?",
		StateTombstoned, now.Unix(), sessionID, cutoff.Unix())
}

// HasHistory reports whether the chat ever had a session, current or not.
func (s *Store) HasHistory(ctx context.Context, userHash, chatID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions WHERE user_hash = ? AND chat_id = ?", userHash, chatID).Scan(&n)
	return n > 0, err
}

func (s *Store) exec1(ctx context.Context, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w (%d rows)", ErrNotFound, n)
	}
	return nil
}
