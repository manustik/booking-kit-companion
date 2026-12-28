//go:build !sqlite

package integration

import (
	"path/filepath"
	"testing"

	"github.com/manustik/booking-kit-companion/internal/state"
)

func openTestStore(t *testing.T, dir string) state.Backend {
	t.Helper()
	store, err := state.Open(filepath.Join(dir, "companion-state.json"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
