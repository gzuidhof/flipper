package state

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/plan"
	"github.com/gzuidhof/flipper/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemoryStoreEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewMemoryStore(3)

	for _, msg := range []string{"a", "b", "c", "d"} {
		require.NoError(t, s.AppendEvent(ctx, Event{Message: msg}))
	}

	events, err := s.Events(ctx, 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Equal(t, "d", events[0].Message)
	assert.Equal(t, uint64(4), events[0].Seq)
	assert.Equal(t, "b", events[2].Message)

	events, err = s.Events(ctx, 0, 1)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "d", events[0].Message)
}

func TestMemoryStoreDoesNotShareMemory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewMemoryStore(0)

	g := Group{ID: "g", Servers: []Server{{ID: "1", Name: "before"}}}
	require.NoError(t, s.SaveGroup(ctx, g))
	g.Servers[0].Name = "after"

	groups, err := s.Groups(ctx)
	require.NoError(t, err)
	assert.Equal(t, "before", groups[0].Servers[0].Name)

	groups[0].Servers[0].Name = "changed"
	groups, err = s.Groups(ctx)
	require.NoError(t, err)
	assert.Equal(t, "before", groups[0].Servers[0].Name)
}

func testState(target string) plan.State {
	servers := []*resource.WithStatus[resource.Server]{
		resource.NewWithStatus(resource.Server{Provider: resource.ProviderNameMock, MockID: 1, ServerName: "server-1",
			PublicIPv4: netip.MustParseAddr("10.0.0.1")}, resource.State{Status: resource.StatusHealthy}),
		resource.NewWithStatus(resource.Server{Provider: resource.ProviderNameMock, MockID: 2, ServerName: "server-2",
			PublicIPv4: netip.MustParseAddr("10.0.0.2")}, resource.State{Status: resource.StatusUnhealthy}),
	}
	flips := []resource.FloatingIP{{Provider: resource.ProviderNameMock, MockID: 100, FloatingIPName: "fip",
		IP: netip.MustParseAddr("192.0.2.1"), CurrentTarget: target}}
	return plan.NewState(flips, servers)
}

func messages(t *testing.T, s Store) []string {
	t.Helper()
	events, err := s.Events(context.Background(), 0, 100)
	require.NoError(t, err)
	msgs := make([]string, 0, len(events))
	for i := len(events) - 1; i >= 0; i-- {
		msgs = append(msgs, events[i].Message)
	}
	return msgs
}

type testListener struct {
	changes int
	checks  []CheckEvent
}

func (l *testListener) Changed()             { l.changes++ }
func (l *testListener) Checked(e CheckEvent) { l.checks = append(l.checks, e) }

func TestRecorder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := NewMemoryStore(0)
	listener := &testListener{}
	r := NewRecorder(store, slog.Default(), listener)

	// Hooks for unknown groups are ignored.
	r.StateUpdated("g", testState("2"))
	groups, err := store.Groups(ctx)
	require.NoError(t, err)
	assert.Empty(t, groups)

	r.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "Group", Provider: "mock"})
	r.StateUpdated("g", testState("2"))

	p := plan.Plan{Actions: []plan.ReassignFloatingIPAction{{FloatingIPID: "100", ServerID: "1"}}}
	r.PlanComputed("g", p)

	groups, err = store.Groups(ctx)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	g := groups[0]
	assert.True(t, g.HasResources)
	assert.Len(t, g.Servers, 2)
	assert.Equal(t, "unhealthy", g.Servers[1].Status)
	require.Len(t, g.PendingActions, 1)
	assert.Equal(t, "fip (192.0.2.1): server-2 → server-1", g.PendingActions[0].String())

	r.PlanStarted("g", p)
	groups, err = store.Groups(ctx)
	require.NoError(t, err)
	require.NotNil(t, groups[0].LastPlan())
	assert.Equal(t, PlanExecuting, groups[0].LastPlan().Status)
	assert.Equal(t, "server-2", groups[0].LastPlan().Actions[0].FromServerName)

	r.PlanExecuted("g", p, time.Now(), nil)
	r.StateUpdated("g", testState("1"))

	// Polling errors are only logged when they start and stop.
	r.ResourcesPolled("g", time.Now(), errors.New("boom"))
	r.ResourcesPolled("g", time.Now(), errors.New("boom"))
	r.ResourcesPolled("g", time.Now(), nil)
	r.ResourcesPolled("g", time.Now(), nil)

	groups, err = store.Groups(ctx)
	require.NoError(t, err)
	g = groups[0]
	assert.Empty(t, g.PendingActions)
	require.Len(t, g.Plans, 1)
	assert.Equal(t, PlanExecuted, g.LastPlan().Status)
	assert.Empty(t, g.LastPlan().Error)
	assert.Positive(t, g.LastPlan().Duration)
	assert.Empty(t, g.PollError)

	assert.Equal(t, []string{
		"Started monitoring.",
		"Watching 2 servers and 1 floating IPs.",
		"Executed plan, reassigned 1 floating IPs.",
		"Floating IP fip (192.0.2.1) now points at server-1, was server-2.",
		"Polling the provider failed.",
		"Polling the provider works again.",
	}, messages(t, store))
	assert.Positive(t, listener.changes)
}

func TestDefaultTargets(t *testing.T) {
	t.Parallel()
	server := func(id int64, index int, status resource.Status) *resource.WithStatus[resource.Server] {
		return resource.NewWithStatus(resource.Server{
			Provider: resource.ProviderNameMock, MockID: id, ServerName: fmt.Sprint("server-", id), ResourceIndex: index,
			PublicIPv4: netip.MustParseAddr("10.0.0.1"),
		}, resource.State{Status: status})
	}
	flip := func(id int64, index int, target string) resource.FloatingIP {
		return resource.FloatingIP{
			Provider: resource.ProviderNameMock, MockID: id, FloatingIPName: fmt.Sprint("fip-", id), ResourceIndex: index,
			IP: netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", id)), CurrentTarget: target,
		}
	}
	// Server 2 is down, so fip-101 failed over to server 1. Its default target is still server 2.
	s := plan.NewState(
		[]resource.FloatingIP{flip(100, 0, "1"), flip(101, 1, "1"), flip(102, 0, "99")},
		[]*resource.WithStatus[resource.Server]{server(1, 0, resource.StatusHealthy), server(2, 1, resource.StatusUnhealthy)},
	)
	assert.Equal(t, map[string]string{"100": "1", "101": "2"}, defaultTargets(s))
	// The state itself is not changed.
	assert.Equal(t, "1", s.FloatingIPs["101"].CurrentTarget)
	assert.True(t, s.Servers["2"].IsUnhealthy())
}

func TestCheckHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewMemoryStore(0)
	key := CheckKey{GroupID: "g", ServerID: "1", CheckID: "health__ipv4"}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Three minutes of results every 10 seconds, failing in the second minute.
	for i := range 18 {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		ok := at.Minute() != 1
		require.NoError(t, s.AddCheckResult(ctx, key, at, ok, time.Duration(i+1)*time.Millisecond))
	}

	buckets, err := s.CheckHistory(ctx, key, start, BucketSize)
	require.NoError(t, err)
	require.Len(t, buckets, 3)
	assert.Equal(t, Bucket{Start: start, Count: 6, Sum: 21 * time.Millisecond, Max: 6 * time.Millisecond}, buckets[0])
	assert.Equal(t, 6, buckets[1].Failures)
	assert.Zero(t, buckets[1].Avg())
	assert.Equal(t, 15500*time.Microsecond, buckets[2].Avg())

	// Merged into bigger buckets, and only from since.
	merged, err := s.CheckHistory(ctx, key, start.Add(time.Minute), 5*time.Minute)
	require.NoError(t, err)
	require.Len(t, merged, 1)
	assert.Equal(t, 12, merged[0].Count)
	assert.Equal(t, 6, merged[0].Failures)

	// Other checks have no history.
	none, err := s.CheckHistory(ctx, CheckKey{GroupID: "g"}, start, BucketSize)
	require.NoError(t, err)
	assert.Empty(t, none)
}

// TestCheckHistoryLive checks that the most recent results are also kept in buckets of LiveBucketSize, for
// LiveRetention.
func TestCheckHistoryLive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewMemoryStore(0)
	key := CheckKey{GroupID: "g", ServerID: "1", CheckID: "health__ipv4"}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Half an hour of results every 5 seconds: two per live bucket.
	var last time.Time
	for i := range 360 {
		last = start.Add(time.Duration(i) * 5 * time.Second)
		require.NoError(t, s.AddCheckResult(ctx, key, last, i%2 == 0, time.Millisecond))
	}

	live, err := s.CheckHistory(ctx, key, start, LiveBucketSize)
	require.NoError(t, err)
	// Only the last LiveRetention is kept in live buckets.
	require.Len(t, live, int(LiveRetention/LiveBucketSize))
	assert.Equal(t, last.Truncate(LiveBucketSize), live[len(live)-1].Start)
	assert.Equal(t, Bucket{Start: live[0].Start, Count: 2, Failures: 1, Sum: time.Millisecond, Max: time.Millisecond}, live[0])

	// Merged into bigger live buckets, from since.
	merged, err := s.CheckHistory(ctx, key, last.Truncate(30*time.Second), 30*time.Second)
	require.NoError(t, err)
	require.Len(t, merged, 1)
	assert.Equal(t, 6, merged[0].Count)

	// Minute buckets still go back to the start.
	minutes, err := s.CheckHistory(ctx, key, start, BucketSize)
	require.NoError(t, err)
	assert.Len(t, minutes, 30)
}

func TestCheckHistoryRetention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewMemoryStore(0)
	key := CheckKey{GroupID: "g", ServerID: "1", CheckID: "c"}
	gone := CheckKey{GroupID: "g", ServerID: "2", CheckID: "c"}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	require.NoError(t, s.AddCheckResult(ctx, gone, start, true, time.Millisecond))
	// Eight days of results, every minute.
	minutes := int((HistoryRetention + 24*time.Hour) / time.Minute)
	for i := range minutes {
		require.NoError(t, s.AddCheckResult(ctx, key, start.Add(time.Duration(i)*time.Minute), true, time.Millisecond))
	}
	last := start.Add(time.Duration(minutes-1) * time.Minute)

	// The last day by the minute, the six days before by the quarter hour.
	h := s.history[key]
	assert.Len(t, h.fine, int(FineRetention/BucketSize))
	assert.Len(t, h.coarse, int((HistoryRetention-FineRetention)/CoarseBucketSize))
	assert.Equal(t, 15, h.coarse[0].Count)
	// The check that stopped reporting is dropped once its history is too old.
	assert.NotContains(t, s.history, gone)

	// A week, merged into hours: the coarse and fine buckets line up.
	hours, err := s.CheckHistory(ctx, key, last.Add(-HistoryRetention), time.Hour)
	require.NoError(t, err)
	assert.Len(t, hours, int(HistoryRetention/time.Hour)) // The last result is at the end of an hour.
	total := 0
	for _, b := range hours {
		total += b.Count
	}
	assert.Equal(t, len(h.fine)+15*len(h.coarse), total)
}

func TestEventsRetentionAndPaging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := NewMemoryStore(0)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// Eight days of an event every hour.
	for i := range 8 * 24 {
		require.NoError(t, s.AppendEvent(ctx, Event{Time: start.Add(time.Duration(i) * time.Hour)}))
	}
	assert.Len(t, s.events, 7*24+1) // Exactly 7 days back is still kept.

	latest, err := s.Events(ctx, 0, 10)
	require.NoError(t, err)
	assert.Equal(t, uint64(8*24), latest[0].Seq)
	older, err := s.Events(ctx, latest[9].Seq, 10)
	require.NoError(t, err)
	assert.Equal(t, latest[9].Seq-1, older[0].Seq)
	assert.Len(t, older, 10)
	oldest, err := s.Events(ctx, s.events[2].Seq, 10)
	require.NoError(t, err)
	assert.Len(t, oldest, 2)
}

func TestRecorderNotified(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore(0)
	r := NewRecorder(store, slog.Default(), nil)
	r.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "Group"})

	r.Notified("g", nil)
	r.Notified("g", errors.New("webhook 500"))
	r.Notified("g", errors.New("webhook 500"))
	groups, err := store.Groups(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "webhook 500", groups[0].NotifyError)
	assert.False(t, groups[0].NotifyErrorSince.IsZero())

	r.Notified("g", nil)
	groups, err = store.Groups(context.Background())
	require.NoError(t, err)
	assert.Empty(t, groups[0].NotifyError)

	// Only the start and end of the failures are logged.
	assert.Equal(t, []string{"Started monitoring.", "Sending a notification failed.", "Notifications are sent again."},
		messages(t, store))
}

func TestSplitCheckID(t *testing.T) {
	t.Parallel()
	for id, want := range map[string][2]string{
		"health__ipv4":           {"health", "ipv4"},
		"health__ipv6":           {"health", "ipv6"},
		"api__healthcheck__ipv4": {"api__healthcheck", "ipv4"},
		"plain":                  {"plain", ""},
		"odd__ipv5":              {"odd__ipv5", ""},
	} {
		configID, ipVersion := splitCheckID(id)
		assert.Equal(t, want, [2]string{configID, ipVersion}, id)
	}
}

func TestServerIncidents(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var s Server

	s.startIncident(start, []string{"Health (ipv4): timeout"})
	require.Len(t, s.Incidents, 1)
	assert.True(t, s.Incidents[0].End.IsZero())
	s.endIncident(start.Add(5 * time.Minute))
	assert.Equal(t, start.Add(5*time.Minute), s.Incidents[0].End)
	// Ending again changes nothing.
	s.endIncident(start.Add(time.Hour))
	assert.Equal(t, start.Add(5*time.Minute), s.Incidents[0].End)

	// An incident whose end wasn't seen ends when the next one starts.
	s.startIncident(start.Add(time.Hour), nil)
	s.startIncident(start.Add(2*time.Hour), nil)
	require.Len(t, s.Incidents, 3)
	assert.Equal(t, start.Add(2*time.Hour), s.Incidents[1].End)

	// Incidents that ended longer ago than the retention are forgotten.
	s.startIncident(start.Add(IncidentRetention+time.Hour), nil)
	assert.Len(t, s.Incidents, 3)
	assert.Equal(t, start.Add(time.Hour), s.Incidents[0].Start)

	// At most maxIncidents are kept.
	for i := range maxIncidents + 5 {
		s.startIncident(start.Add(IncidentRetention+2*time.Hour+time.Duration(i)*time.Minute), nil)
	}
	assert.Len(t, s.Incidents, maxIncidents)
}
