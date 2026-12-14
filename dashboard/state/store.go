package state

import (
	"cmp"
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
	// Events returns up to limit events, newest first: the most recent ones if before is 0, else the ones before
	// the event with sequence number before.
	Events(ctx context.Context, before uint64, limit int) ([]Event, error)

	// AddCheckResult adds a check result to the history of a check. Results of a check arrive in order. The
	// history is kept in buckets of BucketSize for FineRetention, then of CoarseBucketSize up to HistoryRetention,
	// and the last LiveRetention also in buckets of LiveBucketSize.
	AddCheckResult(ctx context.Context, key CheckKey, at time.Time, ok bool, d time.Duration) error
	// CheckHistory returns the history of a check from since, merged into buckets of size (a multiple of
	// LiveBucketSize, or of BucketSize from BucketSize), oldest first. Buckets without results are left out.
	// Buckets smaller than BucketSize only go back LiveRetention.
	CheckHistory(ctx context.Context, key CheckKey, since time.Time, size time.Duration) ([]Bucket, error)
}

// MemoryStore is a Store that keeps everything in memory. It keeps events for EventRetention (up to a maximum
// number), and check history for HistoryRetention.
type MemoryStore struct {
	mu sync.RWMutex

	groups     map[string]Group
	groupOrder []string

	maxEvents int
	events    []Event // oldest first
	seq       uint64

	// The check history has its own lock: it is written on every check result.
	historyMu sync.RWMutex
	history   map[CheckKey]*checkHistory
	lastSweep time.Time
}

var _ Store = (*MemoryStore)(nil)

// A MemoryStore keeps events for EventRetention, and at most DefaultMaxEvents by default.
const (
	EventRetention   = 7 * 24 * time.Hour
	DefaultMaxEvents = 10000
)

// NewMemoryStore creates an empty in-memory store that keeps up to maxEvents events.
// If maxEvents is not positive, DefaultMaxEvents is used.
func NewMemoryStore(maxEvents int) *MemoryStore {
	if maxEvents <= 0 {
		maxEvents = DefaultMaxEvents
	}
	return &MemoryStore{
		groups:    make(map[string]Group),
		maxEvents: maxEvents,
		history:   make(map[CheckKey]*checkHistory),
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

// AppendEvent adds an event to the log, dropping events that are too old or too many.
func (s *MemoryStore) AppendEvent(_ context.Context, e Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seq++
	e.Seq = s.seq
	s.events = append(s.events, e)

	// Trim in batches, so the log isn't shifted on every event once it is full.
	drop := 0
	if over := len(s.events) - s.maxEvents; over > s.maxEvents/10 {
		drop = over
	}
	cutoff := e.Time.Add(-EventRetention)
	for drop < len(s.events) && s.events[drop].Time.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		s.events = slices.Delete(s.events, 0, drop)
	}
	return nil
}

// Events returns up to limit events, newest first: the most recent ones if before is 0, else the ones before the
// event with sequence number before.
func (s *MemoryStore) Events(_ context.Context, before uint64, limit int) ([]Event, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Events are ordered by sequence number.
	end := len(s.events)
	if before > 0 {
		end, _ = slices.BinarySearchFunc(s.events, before, func(e Event, seq uint64) int {
			return cmp.Compare(e.Seq, seq)
		})
	}
	n := min(limit, end)
	events := make([]Event, 0, n)
	for i := end - 1; i >= end-n; i-- {
		events = append(events, s.events[i])
	}
	return events, nil
}
