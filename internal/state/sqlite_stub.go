//go:build !sqlite

package state

import "errors"

// ErrSQLiteUnsupported is returned by OpenSQLite in builds compiled without the `sqlite` tag.
var ErrSQLiteUnsupported = errors.New("sqlite state backend is not compiled into this binary; rebuild with `-tags sqlite`")

// SQLiteStore is a placeholder so Backend assertions compile in default (zero-dependency) builds.
type SQLiteStore struct{}

// Close satisfies Backend for the placeholder.
func (*SQLiteStore) Close() error { return nil }

// Snapshot satisfies Backend for the placeholder.
func (*SQLiteStore) Snapshot() State { return State{} }

// Update satisfies Backend for the placeholder.
func (*SQLiteStore) Update(func(*State) error) error { return ErrSQLiteUnsupported }

// OpenSQLite reports that SQLite support is not compiled into this build.
func OpenSQLite(string) (Backend, error) {
	return nil, ErrSQLiteUnsupported
}
