//go:build sqlite

package state

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSQLiteStorePersistsStateAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.sqlite")
	store, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	cursor := int64(7)
	err = store.Update(func(st *State) error {
		st.Cursor = &cursor
		st.Bookings = append(st.Bookings, Booking{ID: "booking-1", Status: "confirmed", StartsAt: now, EndsAt: now.Add(time.Hour), Summary: "Haircut"})
		st.Deliveries = append(st.Deliveries, Delivery{ID: "evt-7", EventSeq: 7, EventKind: "booking.created", Body: []byte(`{"seq":7}`), Status: DeliveryPending, CreatedAt: now})
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	// Snapshot is a deep copy.
	snapshot := store.Snapshot()
	snapshot.Bookings[0].Summary = "mutated"
	snapshot.Deliveries[0].Status = "mutated"
	again := store.Snapshot()
	if again.Bookings[0].Summary != "Haircut" || again.Deliveries[0].Status != DeliveryPending {
		t.Fatalf("Snapshot leaked internal state: %+v", again)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	persisted := reopened.Snapshot()
	if persisted.Cursor == nil || *persisted.Cursor != 7 {
		t.Fatalf("cursor = %v", persisted.Cursor)
	}
	if len(persisted.Bookings) != 1 || persisted.Bookings[0].Summary != "Haircut" {
		t.Fatalf("bookings = %+v", persisted.Bookings)
	}
	if len(persisted.Deliveries) != 1 || persisted.Deliveries[0].EventKind != "booking.created" {
		t.Fatalf("deliveries = %+v", persisted.Deliveries)
	}
}

func TestSQLiteUpdateIsAtomicAndSerializesConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	store, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer store.Close()

	sentinel := errors.New("abort")
	err = store.Update(func(st *State) error {
		st.Bookings = append(st.Bookings, Booking{ID: "kept"})
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("Update error = %v, want sentinel", err)
	}
	if got := len(store.Snapshot().Bookings); got != 0 {
		t.Fatalf("failed Update persisted %d bookings", got)
	}

	// Two handles on the same database (as two processes would) update concurrently.
	second, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("second OpenSQLite: %v", err)
	}
	defer second.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 80)
	for _, handle := range []*SQLiteStore{store.(*SQLiteStore), second.(*SQLiteStore)} {
		for w := 0; w < 20; w++ {
			wg.Add(1)
			go func(h *SQLiteStore, worker int) {
				defer wg.Done()
				for i := 0; i < 2; i++ {
					err := h.Update(func(st *State) error {
						st.Bookings = append(st.Bookings, Booking{ID: fmt.Sprintf("b-%d-%d", worker, i)})
						return nil
					})
					if err != nil {
						errs <- err
						return
					}
				}
			}(handle, w)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Update: %v", err)
	}
	if got := len(store.Snapshot().Bookings); got != 80 {
		t.Fatalf("bookings after concurrent updates = %d, want 80", got)
	}
}

func TestSQLiteOpenRequiresPath(t *testing.T) {
	if _, err := OpenSQLite("   "); err == nil {
		t.Fatal("OpenSQLite with empty path should fail")
	}
}
