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

	"github.com/google/uuid"
	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/dashboard/state"
	"github.com/gzuidhof/flipper/plan"
	"github.com/gzuidhof/flipper/resource"
	"github.com/gzuidhof/flipper/view/template"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestHandlers(t *testing.T) {
	t.Parallel()
	d := New(state.NewMemoryStore(0), slog.Default())
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "My Group", Provider: "mock", ReadOnly: true})
	d.recorder.StateUpdated("g", testState("2"))
	p := plan.Plan{ID: uuid.MustParse("0d4c0ffe-0000-4000-8000-000000000000"),
		Actions: []plan.ReassignFloatingIPAction{{FloatingIPID: "100", ServerID: "1"}}}
	d.recorder.PlanComputed("g", p)
	d.recorder.PlanStarted("g", p)
	d.recorder.PlanExecuted("g", p, time.Now(), errors.New("provider said no"))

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
	// The plan, in the plans tab.
	assert.Contains(t, page, `>0d4c0ffe<`)
	assert.Contains(t, page, "provider said no")
	assert.Contains(t, page, `<script src="/static/dashboard.js`)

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
	d.hub.Checked(state.CheckEvent{GroupID: "g", ServerID: "1", CheckID: "health__ipv4", OK: true, Duration: 1200 * time.Microsecond})
	assert.JSONEq(t, `{"key":"g/1/health__ipv4","at":"0001-01-01T00:00:00Z","ok":true,"latency":"1.2 ms"}`,
		readEvent())
}

func TestHistoryBubbles(t *testing.T) {
	t.Parallel()
	var history []SampleView
	for i := range 25 {
		history = append(history, SampleView{Sample: state.Sample{OK: i != 24, Error: "boom"}})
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
		return SampleView{Sample: state.Sample{At: start.Add(time.Duration(sec) * time.Second), OK: ok, Duration: d}}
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
	failing := state.Check{State: "healthy", Fall: 1, FallThreshold: 3, History: []state.Sample{{OK: false}}}
	assert.Equal(t, Streak{Text: "✕ 1/3", Level: "warn",
		Title: "1 of the 3 failures in a row needed to turn unhealthy"}, streakFor(failing))

	down := state.Check{State: "unhealthy", Fall: 7, FallThreshold: 3, History: []state.Sample{{OK: false}}}
	assert.Equal(t, "✕ 7", streakFor(down).Text)

	recovering := state.Check{State: "unhealthy", Rise: 1, RiseThreshold: 2, History: []state.Sample{{OK: true}}}
	assert.Equal(t, "✓ 1/2", streakFor(recovering).Text)

	assert.Equal(t, "Failure 2 of 3 before turning unhealthy",
		sampleStreak(failing, state.Sample{OK: false, Fall: 2, State: "healthy"}))
	assert.Equal(t, "Pass 5 in a row", sampleStreak(failing, state.Sample{OK: true, Rise: 5, State: "healthy"}))
}

func TestServerDetail(t *testing.T) {
	t.Parallel()
	d := New(state.NewMemoryStore(0), slog.Default())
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

func TestBuildPlans(t *testing.T) {
	t.Parallel()
	at := func(sec int) time.Time { return time.Date(2026, 1, 1, 0, 0, sec, 0, time.UTC) }
	groups := []state.Group{
		{
			ID: "a", DisplayName: "A", ReadOnly: true,
			Servers:        []state.Server{{ID: "1", Status: "healthy"}, {ID: "2", Status: "unhealthy"}},
			PendingActions: []state.Action{{FloatingIPID: "f", FromServerID: "2", ServerID: "1"}},
		},
		{
			ID: "b", DisplayName: "B",
			Plans: []state.PlanRecord{
				{ID: "p1", Status: state.PlanExecuted, Started: at(1), Duration: time.Millisecond},
				{ID: "p2", Status: state.PlanFailed, Started: at(3), Error: "boom"},
				{ID: "p3", Status: state.PlanExecuting, Started: at(2)},
			},
		},
	}

	plans := buildPlans(groups)
	keys := make([]string, 0, len(plans))
	for _, p := range plans {
		keys = append(keys, p.Key)
	}
	// Pending plans first, then the executed ones, newest first.
	assert.Equal(t, []string{"pending-a", "plan-p2", "plan-p3", "plan-p1"}, keys)

	assert.Equal(t, "read-only", plans[0].Status)
	assert.Equal(t, 1, plans[0].Step)
	assert.Equal(t, "error", plans[0].Actions[0].FromLevel)
	assert.Equal(t, "ok", plans[0].Actions[0].ToLevel)
	assert.Equal(t, "Failed", plans[1].Label)
	assert.Equal(t, 3, plans[1].Step)
	assert.Equal(t, 2, plans[2].Step)
}

func TestBuildPlanDiagram(t *testing.T) {
	t.Parallel()
	g := state.Group{
		Servers: []state.Server{{ID: "1", Name: "s1", Status: "unhealthy"}, {ID: "2", Name: "s2", Status: "healthy"},
			{ID: "3", Name: "s3", Status: "healthy"}},
		FloatingIPs: []state.FloatingIP{{ID: "a", Name: "a", TargetID: "2"}, {ID: "b", Name: "b", TargetID: "2"},
			{ID: "c", Name: "c", TargetID: "3"}},
	}
	assert.Nil(t, buildPlanDiagram(nil, g))

	d := buildPlanDiagram([]PlanActionView{
		{Action: state.Action{FloatingIPID: "a", FloatingIPName: "a", FromServerID: "1", FromServerName: "s1",
			ServerID: "2", ServerName: "s2"}},
		// A floating IP that is no longer in the group, and was unassigned.
		{Action: state.Action{FloatingIPID: "gone", FloatingIPName: "gone", ServerID: "2", ServerName: "s2"}},
	}, g)
	require.NotNil(t, d)

	// All the group's resources, and the floating IP that is gone.
	require.Len(t, d.FloatingIPs, 4)
	assert.Len(t, d.Servers, 3)
	assert.Equal(t, "error", d.Servers[0].Level)
	assert.True(t, d.FloatingIPs[0].Moved)
	assert.False(t, d.FloatingIPs[1].Moved)
	assert.True(t, d.FloatingIPs[3].Moved)

	kinds := make([]string, 0, len(d.Edges))
	for _, e := range d.Edges {
		kinds = append(kinds, e.Kind)
	}
	// b and c don't move; a moves from s1 to s2; gone was unassigned and moves to s2. The moves go on top.
	assert.Equal(t, []string{edgeUnchanged, edgeUnchanged, edgeBefore, edgeMoved, edgeMoved}, kinds)
	for _, b := range append(d.FloatingIPs, d.Servers...) {
		assert.GreaterOrEqual(t, b.Y, 0)
		assert.LessOrEqual(t, b.Y+b.H, d.Height)
		assert.LessOrEqual(t, b.X+b.W, d.Width)
	}
}
