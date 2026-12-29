// Package state persists the companion's cursor, known bookings, reminders and webhook deliveries
// in a single JSON file using atomic replace writes (0600 permissions).
package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	ReminderPending   = "pending"
	ReminderSent      = "sent"
	ReminderFailed    = "failed"
	ReminderCancelled = "cancelled"

	DeliveryPending   = "pending"
	DeliveryDelivered = "delivered"
	DeliveryDLQ       = "dlq"
)

// Reminder is a scheduled pre-booking notification.
type Reminder struct {
	ID            string     `json:"id"`
	BookingID     string     `json:"booking_id"`
	OffsetSeconds int64      `json:"offset_seconds"`
	DueAt         time.Time  `json:"due_at"`
	StartsAt      time.Time  `json:"starts_at"`
	Summary       string     `json:"summary"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts,omitempty"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}

// Delivery is a queued webhook delivery for one outbox event. TargetID is empty for the legacy
// single WEBHOOK_URL target and holds the configured webhook target id for multi-target setups
// (the Delivery ID is then "<target_id>:<event_id>" so every target tracks attempts separately).
type Delivery struct {
	ID              string          `json:"id"`
	TargetID        string          `json:"target_id,omitempty"`
	EventSeq        int64           `json:"event_seq"`
	EventID         string          `json:"event_id"`
	EventKind       string          `json:"event_kind"`
	EventOccurredAt time.Time       `json:"event_occurred_at"`
	Body            json.RawMessage `json:"body"`
	Status          string          `json:"status"`
	Attempts        int             `json:"attempts"`
	NextAttemptAt   *time.Time      `json:"next_attempt_at,omitempty"`
	LastAttemptAt   *time.Time      `json:"last_attempt_at,omitempty"`
	DeliveredAt     *time.Time      `json:"delivered_at,omitempty"`
	LastStatusCode  int             `json:"last_status_code,omitempty"`
	LastError       string          `json:"last_error,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
}

// Booking is the projection used for reminders and the iCal feed.
type Booking struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	StartsAt   time.Time `json:"starts_at"`
	EndsAt     time.Time `json:"ends_at"`
	Summary    string    `json:"summary"`
	UpdatedSeq int64     `json:"updated_seq"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// State is the full persistent state of the companion.
type State struct {
	Cursor     *int64     `json:"cursor,omitempty"`
	Bookings   []Booking  `json:"bookings,omitempty"`
	Reminders  []Reminder `json:"reminders,omitempty"`
	Deliveries []Delivery `json:"deliveries,omitempty"`
}

// Store is a mutex-protected JSON-file state store.
type Store struct {
	mu    sync.Mutex
	path  string
	state State
}

// Open loads the state file if it exists. An empty path keeps state in memory only.
func Open(path string) (*Store, error) {
	store := &Store{path: path}
	if path == "" {
		return store, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, fmt.Errorf("read state file %s: %w", path, err)
	}
	if len(data) == 0 {
		return store, nil
	}
	if err := json.Unmarshal(data, &store.state); err != nil {
		return nil, fmt.Errorf("parse state file %s: %w", path, err)
	}
	return store, nil
}

// Close releases the store; the JSON store has no open handles.
func (s *Store) Close() error {
	return nil
}

// Update runs fn under the store lock and atomically persists the resulting state.
func (s *Store) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(&s.state); err != nil {
		return err
	}
	if s.path == "" {
		return nil
	}
	return writeAtomic(s.path, &s.state)
}

// Snapshot returns a deep copy of the current state (via a JSON round-trip).
func (s *Store) Snapshot() State {
	s.mu.Lock()
	data, _ := json.Marshal(s.state)
	s.mu.Unlock()
	var copy State
	_ = json.Unmarshal(data, &copy)
	return copy
}

func writeAtomic(path string, state *State) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create state directory: %w", err)
		}
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".companion-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary state file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("chmod temporary state file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temporary state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close temporary state file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("replace state file: %w", err)
	}
	return nil
}
