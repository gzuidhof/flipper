package state

import (
	"context"
	"slices"
	"time"
)

// Check results are kept for HistoryRetention, in buckets of BucketSize.
const (
	BucketSize       = time.Minute
	HistoryRetention = 24 * time.Hour
)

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
	cutoff := at.Add(-HistoryRetention)

	s.historyMu.Lock()
	defer s.historyMu.Unlock()

	buckets := s.history[key]
	switch n := len(buckets); {
	case n > 0 && !start.After(buckets[n-1].Start):
		// The current bucket, or (if results arrive slightly out of order) an earlier one.
		i := n - 1
		for i > 0 && buckets[i].Start.After(start) {
			i--
		}
		buckets[i].add(ok, d)
	default:
		b := Bucket{Start: start}
		b.add(ok, d)
		buckets = append(buckets, b)
	}
	// Drop what is too old. Results arrive in order, so it is at the front.
	if i := slices.IndexFunc(buckets, func(b Bucket) bool { return b.Start.After(cutoff) }); i > 0 {
		buckets = slices.Delete(buckets, 0, i)
	}
	s.history[key] = buckets

	// Checks of servers that were removed stop reporting: drop their history once it is too old.
	if at.Sub(s.lastSweep) > historySweepInterval {
		s.lastSweep = at
		for k, bs := range s.history {
			if len(bs) == 0 || !bs[len(bs)-1].Start.After(cutoff) {
				delete(s.history, k)
			}
		}
	}
	return nil
}

// CheckHistory returns the history of a check from since, merged into buckets of size (a multiple of
// BucketSize), oldest first. Buckets without results are left out.
func (s *MemoryStore) CheckHistory(_ context.Context, key CheckKey, since time.Time, size time.Duration) ([]Bucket, error) {
	size = max(size, BucketSize)

	s.historyMu.RLock()
	defer s.historyMu.RUnlock()

	var out []Bucket
	for _, b := range s.history[key] {
		if b.Start.Before(since.Truncate(BucketSize)) {
			continue
		}
		start := b.Start.Truncate(size)
		if n := len(out); n > 0 && out[n-1].Start.Equal(start) {
			out[n-1].merge(b)
			continue
		}
		b.Start = start
		out = append(out, b)
	}
	return out, nil
}
