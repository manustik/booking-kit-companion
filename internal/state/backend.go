package state

// Backend is the persistent state contract used by the companion and its HTTP handlers.
// Implementations must be safe for concurrent use: Snapshot returns a deep copy and Update
// serializes read-modify-write cycles.
type Backend interface {
	Snapshot() State
	Update(fn func(*State) error) error
	Close() error
}

var (
	_ Backend = (*Store)(nil)
	_ Backend = (*SQLiteStore)(nil)
)
