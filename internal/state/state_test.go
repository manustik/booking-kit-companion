package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStorePersistsStateAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	now := time.Date(2026, 7, 14, 6, 0, 0, 0, time.UTC)
	cursor := int64(7)
	err = store.Update(func(st *State) error {
		st.Cursor = &cursor
		st.Bookings = append(st.Bookings, Booking{
			ID:         "booking-1",
			Status:     "confirmed",
			StartsAt:   now.Add(24 * time.Hour),
			EndsAt:     now.Add(25 * time.Hour),
			Summary:    "Haircut",
			UpdatedSeq: 7,
			UpdatedAt:  now,
		})
		st.Deliveries = append(st.Deliveries, Delivery{
			ID:        "evt-7",
			EventSeq:  7,
			EventID:   "evt-7",
			EventKind: "booking.created",
			Body:      []byte(`{"seq":7}`),
			Status:    DeliveryPending,
			CreatedAt: now,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	snapshot := reopened.Snapshot()
	if snapshot.Cursor == nil || *snapshot.Cursor != 7 {
		t.Fatalf("cursor = %v", snapshot.Cursor)
	}
	if len(snapshot.Bookings) != 1 || snapshot.Bookings[0].Summary != "Haircut" {
		t.Fatalf("bookings = %+v", snapshot.Bookings)
	}
	if len(snapshot.Deliveries) != 1 || snapshot.Deliveries[0].Status != DeliveryPending {
		t.Fatalf("deliveries = %+v", snapshot.Deliveries)
	}

	// Snapshot must be a deep copy: mutating it must not affect the store.
	snapshot.Bookings[0].Summary = "mutated"
	snapshot.Deliveries[0].Status = "mutated"
	again := reopened.Snapshot()
	if again.Bookings[0].Summary != "Haircut" || again.Deliveries[0].Status != DeliveryPending {
		t.Fatal("Snapshot leaked internal state")
	}

	if info, err := os.Stat(path); err != nil {
		t.Fatalf("stat state file: %v", err)
	} else if info.Size() == 0 {
		t.Fatal("state file is empty")
	}
}

func TestStoreMemoryOnlyAndErrors(t *testing.T) {
	store, err := Open("")
	if err != nil {
		t.Fatalf("Open empty: %v", err)
	}
	if err := store.Update(func(st *State) error {
		st.Cursor = new(int64)
		*st.Cursor = 1
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if snap := store.Snapshot(); snap.Cursor == nil || *snap.Cursor != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}

	broken := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(broken, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(broken); err == nil {
		t.Fatal("expected parse error for corrupt state file")
	}
}
