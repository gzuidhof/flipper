package state

import (
	"context"
	"slices"
	"time"
)

// Check results are kept in buckets of BucketSize for FineRetention, then in buckets of CoarseBucketSize up to
// HistoryRetention.
const (
	BucketSize       = time.Minute
	FineRetention    = 24 * time.Hour
	CoarseBucketSize = 15 * time.Minute
	HistoryRetention = 7 * 24 * time.Hour
)

// checkHistory is the history of a check in a MemoryStore.
type checkHistory struct {
	// coarse are buckets of CoarseBucketSize older than FineRetention, oldest first.
	coarse []Bucket
	// fine are buckets of BucketSize of the last FineRetention, oldest first.
	fine []Bucket
}

// newest returns the start of the newest bucket, zero if there is none.
func (h *checkHistory) newest() time.Time {
	switch {
	case len(h.fine) > 0:
		return h.fine[len(h.fine)-1].Start
	case len(h.coarse) > 0:
		return h.coarse[len(h.coarse)-1].Start
	default:
		return time.Time{}
	}
}

// CheckKey identifies a check of a server in a group.
type CheckKey struct {
	GroupID  string
	ServerID string
	// CheckID is the ID of the check, suffixed with the IP version (e.g. `health__ipv4`).
	CheckID string
}

// Bucket summarizes the results of a check over a period of time.
type Bucket struct {
	// Start is the start of the period, the period is the bucket size long.
	Start    time.Time
	Count    int
	Failures int
	// Sum and Max are over the durations of the results that passed.
	Sum time.Duration
	Max time.Duration
}

// Passed returns the number of results that passed.
func (b Bucket) Passed() int {
	return b.Count - b.Failures
}

// Avg returns the average duration of the results that passed, zero if none did.
func (b Bucket) Avg() time.Duration {
	if b.Passed() == 0 {
		return 0
	}
	return b.Sum / time.Duration(b.Passed())
}

func (b *Bucket) add(ok bool, d time.Duration) {
	b.Count++
	if !ok {
		b.Failures++
		return
	}
	b.Sum += d
	b.Max = max(b.Max, d)
}

func (b *Bucket) merge(o Bucket) {
	b.Count += o.Count
	b.Failures += o.Failures
	b.Sum += o.Sum
	b.Max = max(b.Max, o.Max)
}

// historySweepInterval is how often the history of checks that stopped reporting is dropped.
const historySweepInterval = 10 * time.Minute

// AddCheckResult adds a check result to the history of a check.
func (s *MemoryStore) AddCheckResult(_ context.Context, key CheckKey, at time.Time, ok bool, d time.Duration) error {
	start := at.Truncate(BucketSize)

	s.historyMu.Lock()
	defer s.historyMu.Unlock()

	h := s.history[key]
	if h == nil {
		h = &checkHistory{}
		s.history[key] = h
	}
	switch n := len(h.fine); {
	case n > 0 && !start.After(h.fine[n-1].Start):
		// The current bucket, or (if results arrive slightly out of order) an earlier one.
		i := n - 1
		for i > 0 && h.fine[i].Start.After(start) {
			i--
		}
		h.fine[i].add(ok, d)
	default:
		b := Bucket{Start: start}
		b.add(ok, d)
		h.fine = append(h.fine, b)
	}

	// Minute buckets older than FineRetention are merged into coarse buckets. Results arrive in order, so the
	// old buckets are at the front.
	fineCutoff := at.Add(-FineRetention)
	old := 0
	for old < len(h.fine) && !h.fine[old].Start.After(fineCutoff) {
		b := h.fine[old]
		b.Start = b.Start.Truncate(CoarseBucketSize)
		if n := len(h.coarse); n > 0 && h.coarse[n-1].Start.Equal(b.Start) {
			h.coarse[n-1].merge(b)
		} else {
			h.coarse = append(h.coarse, b)
		}
		old++
	}
	h.fine = slices.Delete(h.fine, 0, old)

	// Coarse buckets older than HistoryRetention are dropped.
	cutoff := at.Add(-HistoryRetention)
	if i := slices.IndexFunc(h.coarse, func(b Bucket) bool { return b.Start.After(cutoff) }); i > 0 {
		h.coarse = slices.Delete(h.coarse, 0, i)
	} else if i < 0 {
		h.coarse = h.coarse[:0]
	}

	// Checks of servers that were removed stop reporting: drop their history once it is too old.
	if at.Sub(s.lastSweep) > historySweepInterval {
		s.lastSweep = at
		for k, other := range s.history {
			if !other.newest().After(cutoff) {
				delete(s.history, k)
			}
		}
	}
	return nil
}

// CheckHistory returns the history of a check from since, merged into buckets of size (a multiple of
// BucketSize), oldest first. Buckets without results are left out. History older than FineRetention is only kept
// in buckets of CoarseBucketSize, so it comes back in buckets of at least that size.
func (s *MemoryStore) CheckHistory(_ context.Context, key CheckKey, since time.Time, size time.Duration) ([]Bucket, error) {
	size = max(size, BucketSize)

	s.historyMu.RLock()
	defer s.historyMu.RUnlock()

	h := s.history[key]
	if h == nil {
		return nil, nil
	}
	var out []Bucket
	add := func(b Bucket, bucketSize time.Duration) {
		// Buckets that end before since are left out.
		if !b.Start.Add(bucketSize).After(since) {
			return
		}
		start := b.Start.Truncate(max(size, bucketSize))
		if n := len(out); n > 0 && out[n-1].Start.Equal(start) {
			out[n-1].merge(b)
			return
		}
		b.Start = start
		out = append(out, b)
	}
	for _, b := range h.coarse {
		add(b, CoarseBucketSize)
	}
	for _, b := range h.fine {
		add(b, BucketSize)
	}
	return out, nil
}
