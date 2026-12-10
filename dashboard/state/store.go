package state

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Store keeps the dashboard state: the latest snapshot of every group, a log of events and the history of the
// health checks.
//
// The dashboard only talks to the state through this interface, so it can be swapped for a persistent
// implementation (e.g. SQLite) without touching the rest of the package. Implementations must be safe for
// concurrent use, and must not share memory with callers: values passed in may be reused, values returned may
// be modified.
type Store interface {
	// SaveGroup creates or replaces the snapshot of a group.
	SaveGroup(ctx context.Context, g Group) error
	// Groups returns the snapshots of all groups, in the order they were first saved.
	Groups(ctx context.Context) ([]Group, error)

	// AppendEvent adds an event to the log, assigning it the next sequence number.
	AppendEvent(ctx context.Context, e Event) error
	// Events returns up to limit of the most recent events, newest first.
	Events(ctx context.Context, limit int) ([]Event, error)

	// AddCheckResult adds a check result to the history of a check. Results of a check arrive in order. The
	// history is kept in buckets of BucketSize, for HistoryRetention.
	AddCheckResult(ctx context.Context, key CheckKey, at time.Time, ok bool, d time.Duration) error
	// CheckHistory returns the history of a check from since, merged into buckets of size (a multiple of
	// BucketSize), oldest first. Buckets without results are left out.
	CheckHistory(ctx context.Context, key CheckKey, since time.Time, size time.Duration) ([]Bucket, error)
}

// MemoryStore is a Store that keeps everything in memory. It keeps a bounded number of events, and check history
// for HistoryRetention.
type MemoryStore struct {
	mu sync.RWMutex

	groups     map[string]Group
	groupOrder []string

	maxEvents int
	events    []Event // oldest first
	seq       uint64

	// The check history has its own lock: it is written on every check result.
	historyMu sync.RWMutex
	history   map[CheckKey][]Bucket // oldest first
	lastSweep time.Time
}

var _ Store = (*MemoryStore)(nil)

// DefaultMaxEvents is the number of events a MemoryStore keeps by default.
const DefaultMaxEvents = 1000

// NewMemoryStore creates an empty in-memory store that keeps up to maxEvents events.
// If maxEvents is not positive, DefaultMaxEvents is used.
func NewMemoryStore(maxEvents int) *MemoryStore {
	if maxEvents <= 0 {
		maxEvents = DefaultMaxEvents
	}
	return &MemoryStore{
		groups:    make(map[string]Group),
		maxEvents: maxEvents,
		history:   make(map[CheckKey][]Bucket),
	}
}

// SaveGroup creates or replaces the snapshot of a group.
func (s *MemoryStore) SaveGroup(_ context.Context, g Group) error {
	g = g.Clone()

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.groups[g.ID]; !ok {
		s.groupOrder = append(s.groupOrder, g.ID)
	}
	s.groups[g.ID] = g
	return nil
}

// Groups returns the snapshots of all groups, in the order they were first saved.
func (s *MemoryStore) Groups(_ context.Context) ([]Group, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	groups := make([]Group, 0, len(s.groupOrder))
	for _, id := range s.groupOrder {
		groups = append(groups, s.groups[id].Clone())
	}
	return groups, nil
}

// AppendEvent adds an event to the log, dropping the oldest events if there are too many.
func (s *MemoryStore) AppendEvent(_ context.Context, e Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seq++
	e.Seq = s.seq
	s.events = append(s.events, e)
	if over := len(s.events) - s.maxEvents; over > 0 {
		s.events = slices.Delete(s.events, 0, over)
	}
	return nil
}

// Events returns up to limit of the most recent events, newest first.
func (s *MemoryStore) Events(_ context.Context, limit int) ([]Event, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	n := min(limit, len(s.events))
	events := make([]Event, 0, n)
	for i := len(s.events) - 1; i >= len(s.events)-n; i-- {
		events = append(events, s.events[i])
	}
	return events, nil
}
