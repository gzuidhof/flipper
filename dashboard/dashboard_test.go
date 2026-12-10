package dashboard

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/plan"
	"github.com/gzuidhof/flipper/resource"
	"github.com/gzuidhof/flipper/view/template"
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

	events, err := s.Events(ctx, 10)
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Equal(t, "d", events[0].Message)
	assert.Equal(t, uint64(4), events[0].Seq)
	assert.Equal(t, "b", events[2].Message)

	events, err = s.Events(ctx, 1)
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
	events, err := s.Events(context.Background(), 100)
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
	require.NotNil(t, g.LastPlan)
	assert.Empty(t, g.LastPlan.Error)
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

func TestHandlers(t *testing.T) {
	t.Parallel()
	d := New(NewMemoryStore(0), slog.Default())
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "My Group", Provider: "mock", ReadOnly: true})
	d.recorder.StateUpdated("g", testState("2"))

	mux := http.NewServeMux()
	d.RegisterRoutes(mux, template.NewEmbedded())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	get := func(path string) string {
		t.Helper()
		resp, err := http.Get(srv.URL + path) //nolint:noctx // Test.
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(body)
	}

	page := get("/")
	assert.Contains(t, page, "My Group")
	assert.Contains(t, page, "server-2")
	assert.Contains(t, page, "1 of 2 servers unhealthy")
	assert.Contains(t, page, "read-only")
	assert.Contains(t, page, `<svg class="graph"`)

	assert.Contains(t, get("/v1/state"), `"display_name": "My Group"`)

	// The stream starts with a render of the dashboard, and sends another one after a change.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/state/stream", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	reader := bufio.NewReader(resp.Body)
	readEvent := func() string {
		t.Helper()
		var data strings.Builder
		for {
			line, err := reader.ReadString('\n')
			require.NoError(t, err)
			if line == "\n" && data.Len() > 0 {
				return data.String()
			}
			if after, ok := strings.CutPrefix(line, "data: "); ok {
				data.WriteString(after)
			}
		}
	}

	first := readEvent()
	assert.Contains(t, first, "My Group")
	assert.NotContains(t, first, "<html")

	d.recorder.StateUpdated("g", testState("1"))
	assert.Contains(t, readEvent(), "now points at server-1")

	// Check results are streamed as they happen.
	d.hub.Checked(CheckEvent{Key: checkKey("g", "1", "health__ipv4"), OK: true, Latency: "1.2 ms"})
	assert.JSONEq(t, `{"key":"g/1/health__ipv4","at":"0001-01-01T00:00:00Z","ok":true,"duration":0,"latency":"1.2 ms"}`,
		readEvent())
}

func TestHistoryBubbles(t *testing.T) {
	t.Parallel()
	var history []SampleView
	for i := range 25 {
		history = append(history, SampleView{Sample: Sample{OK: i != 24, Error: "boom"}})
	}

	bubbles := historyBubblesFor(history)
	require.Len(t, bubbles, historyBubbles)
	last := bubbles[len(bubbles)-1]
	assert.Equal(t, serverWidth-14, last.CX)
	assert.False(t, last.OK)
	assert.Equal(t, "boom", last.Error)
	assert.Equal(t, last.CX-historyBubbleStep, bubbles[len(bubbles)-2].CX)
	assert.Empty(t, historyBubblesFor(nil))
}

func TestBuildChart(t *testing.T) {
	t.Parallel()
	assert.Nil(t, buildNodeChart([]CheckView{{}}, 0))

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sample := func(sec int, ok bool, d time.Duration) SampleView {
		return SampleView{Sample: Sample{At: start.Add(time.Duration(sec) * time.Second), OK: ok, Duration: d}}
	}
	chart := buildNodeChart([]CheckView{
		{Samples: []SampleView{sample(0, true, 3*time.Millisecond), sample(30, false, time.Second)}},
		{Samples: []SampleView{sample(60, true, 4*time.Millisecond)}},
	}, 100)
	require.NotNil(t, chart)
	assert.Equal(t, "5.0 ms", chart.MaxLabel) // 4 ms rounded up; the failure's duration is ignored.
	assert.Equal(t, "1m 0s", chart.SpanLabel)
	require.Len(t, chart.Series, 2)

	first := chart.Series[0].Samples
	assert.InDelta(t, float64(chart.X), first[0].CX, 0.01)
	assert.InDelta(t, float64(chart.Y), first[1].CY, 0.01) // Failures are drawn at the top.
	assert.NotContains(t, chart.Series[0].Line, "C")       // Only the pass is on the line.
	assert.InDelta(t, float64(chart.X+chart.W), chart.Series[1].Samples[0].CX, 0.01)
}

func TestStreak(t *testing.T) {
	t.Parallel()
	failing := Check{State: "healthy", Fall: 1, FallThreshold: 3, History: []Sample{{OK: false}}}
	assert.Equal(t, Streak{Text: "✕ 1/3", Level: "warn",
		Title: "1 of the 3 failures in a row needed to turn unhealthy"}, streakFor(failing))

	down := Check{State: "unhealthy", Fall: 7, FallThreshold: 3, History: []Sample{{OK: false}}}
	assert.Equal(t, "✕ 7", streakFor(down).Text)

	recovering := Check{State: "unhealthy", Rise: 1, RiseThreshold: 2, History: []Sample{{OK: true}}}
	assert.Equal(t, "✓ 1/2", streakFor(recovering).Text)

	assert.Equal(t, "Failure 2 of 3 before turning unhealthy",
		sampleStreak(failing, Sample{OK: false, Fall: 2, State: "healthy"}))
	assert.Equal(t, "Pass 5 in a row", sampleStreak(failing, Sample{OK: true, Rise: 5, State: "healthy"}))
}

func TestServerDetail(t *testing.T) {
	t.Parallel()
	d := New(NewMemoryStore(0), slog.Default())
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "My Group", Provider: "mock"})
	d.recorder.StateUpdated("g", testState("2"))
	d.recorder.PlanComputed("g", plan.Plan{Actions: []plan.ReassignFloatingIPAction{{FloatingIPID: "100", ServerID: "1"}}})

	mux := http.NewServeMux()
	d.RegisterRoutes(mux, template.NewEmbedded())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	get := func(query string) (int, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + "/dashboard/server?" + query) //nolint:noctx // Test.
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}

	status, body := get("group=g&server=2")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "server-2")
	assert.Contains(t, body, "10.0.0.2")
	assert.Contains(t, body, "Moving away from this server")
	assert.NotContains(t, body, "<html")

	status, _ = get("group=g&server=nope")
	assert.Equal(t, http.StatusNotFound, status)
}

func TestSmoothPathStaysWithinPoints(t *testing.T) {
	t.Parallel()
	assert.Empty(t, smoothPath(nil))
	assert.Equal(t, "M0.0 5.0", smoothPath([]point{{0, 5}}))

	// A spike: the curve must not dip below the baseline (y=10) or rise above the peak (y=0) around it.
	pts := []point{{0, 10}, {10, 10}, {20, 0}, {30, 10}, {40, 10}}
	path := smoothPath(pts)
	var nums []float64
	for _, f := range strings.FieldsFunc(path, func(r rune) bool { return r == ' ' || r == 'M' || r == 'C' }) {
		v, err := strconv.ParseFloat(f, 64)
		require.NoError(t, err)
		nums = append(nums, v)
	}
	for i := 1; i < len(nums); i += 2 { // Every y coordinate, including control points.
		assert.GreaterOrEqual(t, nums[i], 0.0, path)
		assert.LessOrEqual(t, nums[i], 10.0, path)
	}
}
