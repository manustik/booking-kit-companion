//go:build sqlite

package integration

import (
	"path/filepath"
	"testing"

	"github.com/manustik/booking-kit-companion/internal/state"
)

func openTestStore(t *testing.T, dir string) state.Backend {
	t.Helper()
	store, err := state.OpenSQLite(filepath.Join(dir, "companion-state.sqlite"))
	if err != nil {
		t.Fatalf("state.OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
