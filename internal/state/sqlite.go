//go:build sqlite

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver registered as "sqlite"
)

// SQLiteStore persists the companion state document in a single-row SQLite table using
// transactional read-modify-write cycles (BEGIN IMMEDIATE ... COMMIT) in WAL mode. It keeps the
// same State model as the JSON store (the document is stored as JSON) but adds crash-safe
// transactions and safe access from multiple processes sharing the database file.
type SQLiteStore struct {
	mu     sync.Mutex
	db     *sql.DB
	path   string
	closed bool
}

// OpenSQLite opens (creating if needed) the SQLite state database at path.
func OpenSQLite(path string) (Backend, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("sqlite state backend requires a file path (STATE_FILE)")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create state directory: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite state %s: %w", path, err)
	}
	// One connection serializes in-process access and keeps the per-connection PRAGMAs active.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store := &SQLiteStore{db: db, path: path}
	if err := store.init(); err != nil {
		_ = db.Close()
		return nil, err
	}
	restrictSQLiteFiles(path)
	return store, nil
}

func (s *SQLiteStore) init() error {
	ctx := context.Background()
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA busy_timeout=5000",
	} {
		if _, err := s.db.ExecContext(ctx, pragma); err != nil {
			return fmt.Errorf("sqlite state %s: %w", pragma, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS companion_state (
		id             INTEGER PRIMARY KEY CHECK (id = 1),
		data           BLOB NOT NULL,
		updated_at_ms  INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create companion_state table: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO companion_state (id, data, updated_at_ms) VALUES (1, ?, ?)`,
		[]byte(`{}`), time.Now().UnixMilli(),
	); err != nil {
		return fmt.Errorf("initialize companion_state row: %w", err)
	}
	return nil
}

// restrictSQLiteFiles tightens permissions on the database and its WAL sidecars (best effort;
// on Windows the ACL of the parent directory governs access instead).
func restrictSQLiteFiles(path string) {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(name, 0o600)
	}
}

// Snapshot returns a deep copy of the persisted state.
func (s *SQLiteStore) Snapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return State{}
	}
	var data []byte
	if err := s.db.QueryRowContext(context.Background(),
		`SELECT data FROM companion_state WHERE id = 1`).Scan(&data); err != nil {
		return State{}
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}
	}
	return st
}

// Update runs fn on the persisted state inside a single SQLite transaction and commits the
// result atomically. If fn returns an error nothing is written.
func (s *SQLiteStore) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("sqlite state store is closed")
	}
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin state transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	var data []byte
	if err := conn.QueryRowContext(ctx, `SELECT data FROM companion_state WHERE id = 1`).Scan(&data); err != nil {
		return fmt.Errorf("read state: %w", err)
	}
	var st State
	if len(data) > 0 {
		if err := json.Unmarshal(data, &st); err != nil {
			return fmt.Errorf("decode state: %w", err)
		}
	}
	if err := fn(&st); err != nil {
		return err
	}
	encoded, err := json.Marshal(&st)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	if _, err := conn.ExecContext(ctx,
		`UPDATE companion_state SET data = ?, updated_at_ms = ? WHERE id = 1`,
		encoded, time.Now().UnixMilli(),
	); err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit state transaction: %w", err)
	}
	committed = true
	return nil
}

// Close checkpoints the WAL and closes the database.
func (s *SQLiteStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	_, _ = s.db.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)")
	err := s.db.Close()
	restrictSQLiteFiles(s.path)
	return err
}
