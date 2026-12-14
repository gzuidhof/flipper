package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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
	// The plan diagrams in the activity log can't be clicked.
	assert.NotContains(t, page, `data-sim-server`)
	// Names and floating IPs can be copied, in the list and in the graph.
	assert.Contains(t, page, `<button type="button" class="copy" data-copy="server-2"`)
	assert.Contains(t, page, `<g class="g-copy" data-copy="server-2"`)
	assert.Contains(t, page, `<g class="g-copy" data-copy="192.0.2.1"`)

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

// TestStreamView checks that the live updates of a view leave out the other views, for the page to keep.
func TestStreamView(t *testing.T) {
	t.Parallel()
	d := New(state.NewMemoryStore(0), slog.Default())
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "My Group", Provider: "mock"})
	d.recorder.StateUpdated("g", testState("2"))
	mux := http.NewServeMux()
	d.RegisterRoutes(mux, template.NewEmbedded())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	firstUpdate := func(query string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/state/stream"+query, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var data strings.Builder
		reader := bufio.NewReader(resp.Body)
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

	all := firstUpdate("")
	assert.Contains(t, all, `<div class="view-graph">`)
	assert.Contains(t, all, `<div class="view-compact">`)
	assert.Contains(t, all, `<div class="view-list">`)
	assert.Equal(t, 2, strings.Count(all, `<svg class="graph`))
	assert.NotContains(t, all, `data-omitted`)

	compact := firstUpdate("?view=compact")
	assert.Contains(t, compact, `<div class="view-graph" data-omitted></div>`)
	assert.Contains(t, compact, `<div class="view-compact">`)
	assert.Equal(t, 1, strings.Count(compact, `<svg class="graph graph-compact"`))
	assert.Contains(t, compact, `<div class="view-list" data-omitted></div>`)
	assert.Less(t, len(compact), len(all))

	list := firstUpdate("?view=list")
	assert.Contains(t, list, `<div class="view-graph" data-omitted></div>`)
	assert.Contains(t, list, `<div class="view-list">`)
	assert.Equal(t, all, firstUpdate("?view=nonsense"))
}

func TestBuildChart(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w := newChartWindow(now, time.Hour, time.Minute)
	assert.Nil(t, buildNodeChart([]CheckView{{}}, 0, w))

	bucket := func(minutesAgo, count, failures int, avg time.Duration) state.Bucket {
		return state.Bucket{
			Start: now.Add(-time.Duration(minutesAgo) * time.Minute), Count: count, Failures: failures,
			Sum: avg * time.Duration(count-failures), Max: avg,
		}
	}
	chart := buildNodeChart([]CheckView{
		{Buckets: []state.Bucket{bucket(60, 10, 0, 3*time.Millisecond), bucket(30, 10, 10, 0)}},
		{Buckets: []state.Bucket{bucket(0, 5, 1, 4*time.Millisecond)}},
	}, 100, w)
	require.NotNil(t, chart)
	assert.Equal(t, "5.0 ms", chart.MaxLabel) // The highest average, 4 ms, rounded up.
	assert.Equal(t, "1h", chart.SpanLabel)
	require.Len(t, chart.Series, 2)

	first := chart.Series[0].Points
	// A bucket is drawn in its middle: half a minute into the hour.
	assert.InDelta(t, float64(chart.X)+float64(chart.W)/120, first[0].CX, 0.01)
	// A bucket where everything failed has no point on the line, only a diamond at the top.
	assert.Zero(t, first[1].LineY)
	assert.InDelta(t, float64(chart.Y), first[1].FailY, 0.01)
	assert.NotContains(t, chart.Series[0].Line, "C")
	// The bucket that is still filling is drawn at now.
	assert.InDelta(t, float64(chart.X+chart.W), chart.Series[1].Points[0].CX, 0.01)

	labels := make([]string, 0, len(chart.XTicks))
	for _, tick := range chart.XTicks {
		labels = append(labels, tick.Label)
	}
	assert.Equal(t, []string{"1h ago", "45m ago", "30m ago", "15m ago", "now"}, labels)

	// Without an hour of history, the chart starts where the history does.
	short := buildNodeChart([]CheckView{{Buckets: []state.Bucket{bucket(3, 10, 0, time.Millisecond)}}}, 0, w)
	require.NotNil(t, short)
	assert.Equal(t, "3m", short.SpanLabel)
	assert.Equal(t, "3m ago", short.XTicks[0].Label)
}

func TestStreak(t *testing.T) {
	t.Parallel()
	failing := state.Check{State: "healthy", Fall: 1, FallThreshold: 3, History: []state.Sample{{OK: false}}}
	assert.Equal(t, Streak{Text: "✕ 1/3", Level: LevelWarn, Caption: "failures before unhealthy",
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
	assert.Contains(t, body, "No results in the last 15m")

	_, body = get("group=g&server=2&range=6h")
	assert.Contains(t, body, `data-chart-range="6h" aria-selected="true"`)

	status, _ = get("group=g&server=nope")
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = get("group=nope&server=2")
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
	assert.Equal(t, LevelError, plans[0].Actions[0].FromLevel)
	assert.Equal(t, LevelOK, plans[0].Actions[0].ToLevel)
	assert.Equal(t, "Failed", plans[1].Label)
	assert.Equal(t, "Executing", plans[2].Label)
}

func TestBuildPlanDiagram(t *testing.T) {
	t.Parallel()
	g := state.Group{
		Servers: []state.Server{{ID: "1", Name: "s1", Status: "unhealthy"}, {ID: "2", Name: "s2", Status: "healthy"},
			{ID: "3", Name: "s3", Status: "healthy"}},
		FloatingIPs: []state.FloatingIP{{ID: "a", Name: "a", TargetID: "2"}, {ID: "b", Name: "b", TargetID: "2"},
			{ID: "c", Name: "c", TargetID: "3"}},
	}
	// Without moves, the group is drawn as it is.
	still := buildPlanDiagram(nil, g)
	require.NotNil(t, still)
	assert.Len(t, still.Servers, 3)
	assert.Len(t, still.Edges, 3)
	for _, e := range still.Edges {
		assert.Equal(t, edgeUnchanged, e.Kind)
	}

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
	assert.Equal(t, LevelError, d.Servers[0].Level)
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

// TestRenderCharts renders the page and the detail panel of a server with a check and history, so the charts are
// drawn.
func TestRenderCharts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	g := state.Group{
		ID: "g", DisplayName: "Group", HasResources: true, NotifyError: "webhook 500", NotifyErrorSince: now,
		Servers: []state.Server{{ID: "1", Name: "server-1", Status: "healthy", Checks: []state.Check{{
			ID: "health__ipv4", ConfigID: "health", DisplayName: "Health", IPVersion: "ipv4", State: "healthy",
			TLSNotAfter: now.Add(5 * 24 * time.Hour), LastRun: now, LastDuration: time.Millisecond, StatusCode: 200,
			History: []state.Sample{{At: now, OK: true, Duration: time.Millisecond, State: "healthy", Rise: 1}},
		}}}},
	}
	hist := func(_ state.CheckKey, since time.Time, size time.Duration) []state.Bucket {
		return []state.Bucket{
			{Start: since.Add(size).Truncate(size), Count: 4, Failures: 1, Sum: 6 * time.Millisecond, Max: 3 * time.Millisecond},
			{Start: now.Truncate(size), Count: 2, Sum: 4 * time.Millisecond, Max: 2 * time.Millisecond},
		}
	}
	engine := template.NewEmbedded()

	var page bytes.Buffer
	require.NoError(t, template.Page[PageData](engine, "dashboard").ExecuteTemplate(&page,
		buildPage([]state.Group{g}, nil, hist, now)))
	// The points of the charts are drawn by the script from JSON in the page, which also has their tooltips: in the
	// graph node chart, and the failures in the list's mini chart.
	assert.Contains(t, page.String(), `<g data-tip-name="Health v4 · server-1" data-points="graph:g/1/health__ipv4">`)
	assert.Contains(t, page.String(), `<g data-draw="points" data-r="1.8" data-d="3.2" data-color="#2563eb"></g>`)
	assert.Contains(t, page.String(), `<g data-points="mini:g/1/health__ipv4"><g data-draw="mini" data-width="300"></g></g>`)
	assert.NotContains(t, page.String(), `class="g-chart-pt"`)
	for _, kind := range []string{"graph", "mini"} {
		_, after, found := strings.Cut(page.String(), `<script type="application/json" data-points-for="`+kind+`:g/1/health__ipv4">`)
		require.True(t, found, kind)
		text, _, _ := strings.Cut(after, "</script>")
		var points struct {
			S int     `json:"s"`
			F float64 `json:"f"`
			P [][]any `json:"p"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &points), text)
		assert.Equal(t, int(smallChartSize/time.Second), points.S)
		require.Len(t, points.P, 2, kind)
		// Start, results, failures, average and max latency, x, and y on the line.
		assert.Equal(t, []any{float64(4), float64(1), "2.0 ms", "3.0 ms"}, points.P[0][1:5], kind)
		assert.NotNil(t, points.P[0][6], kind)
	}
	// The bars and bubbles are drawn by the script from the check's results, which are in the page once as JSON.
	assert.Contains(t, page.String(), `<span class="hist" data-key="hist-g/1/health__ipv4" data-tip-name="Health v4 · server-1" data-results="g/1/health__ipv4" data-draw="bars"></span>`)
	assert.Contains(t, page.String(), `<g class="g-strip" data-key="strip-g/1/health__ipv4" transform="translate(466 56)" data-draw="bubbles" data-step="7" data-max="20" data-r="2.5"></g>`)
	_, after, found := strings.Cut(page.String(), `<script type="application/json" data-results-for="g/1/health__ipv4">`)
	require.True(t, found)
	text, _, _ := strings.Cut(after, "</script>")
	var results map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &results), text)
	assert.Len(t, results["r"], 1)
	// Certificates, availability and failing notifications.
	// In the list, a certificate that needs attention is a line under its check.
	assert.Contains(t, page.String(), `<tr class="check-note lvl-error" data-key="check-cert-g/1/health__ipv4">`)
	assert.Contains(t, page.String(), "A certificate expires soon")
	assert.Contains(t, page.String(), "Sending notifications is failing")
	assert.Contains(t, page.String(), `title="5 of 6 checks passed">83.3%</strong> of checks passed in the last`)

	detail, ok := buildServerDetail(g, "1", hist, chartRangeByName("24h"), now)
	require.True(t, ok)
	var panel bytes.Buffer
	require.NoError(t, template.Page[ServerDetail](engine, "dashboard").ExecuteBlock(&panel, "server_detail", detail))
	assert.Contains(t, panel.String(), `class="large-chart"`)
	assert.Contains(t, panel.String(), `<g data-tip-name="Health v4 · server-1" data-points="large:g/1/health__ipv4">`)
	assert.Contains(t, panel.String(), `<script type="application/json" data-points-for="large:g/1/health__ipv4">`)
	assert.Contains(t, panel.String(), `data-chart-range="24h" aria-selected="true"`)
	assert.Contains(t, panel.String(), `data-chart-range="7d"`)
	// The check as a card: its state, tiles with the latest numbers, and its certificate.
	assert.Contains(t, panel.String(), `<span class="check-pill">✓ healthy</span>`)
	assert.Contains(t, panel.String(), `<span class="tile-value">✓ 1.0 ms</span>`)
	assert.Contains(t, panel.String(), `<span class="tile-value">5 days</span>`)
	assert.Contains(t, panel.String(), "per 15 minutes")
	// The history starts one bucket into the 24 hours, so the chart does too.
	assert.Contains(t, panel.String(), "23h 45m ago")
}

func TestResultsData(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := buildResultsData(state.Check{RiseThreshold: 2, FallThreshold: 3, History: []state.Sample{
		{At: at, OK: true, Duration: 2 * time.Millisecond, StatusCode: 200, State: "healthy", Rise: 4},
		{At: at, Error: "boom <b>", State: "healthy", Fall: 1},
		{At: at, Error: "boom <b>", State: "unhealthy", Fall: 2},
	}})
	data, err := json.Marshal(d)
	require.NoError(t, err)
	// Errors are kept once, results are compact arrays.
	assert.JSONEq(t, `{"rt":2,"ft":3,"e":["boom <b>"],"r":[
		[1767225600000,true,"2.0 ms",200,"healthy",4,0,-1],
		[1767225600000,false,"",0,"healthy",0,1,0],
		[1767225600000,false,"",0,"unhealthy",0,2,0]]}`, string(data))
}

func TestCertFor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cert := func(in time.Duration) *Cert { return certFor(state.Check{TLSNotAfter: now.Add(in)}, now) }

	assert.Nil(t, certFor(state.Check{}, now))
	assert.Equal(t, LevelOK, cert(30*24*time.Hour).Level)
	assert.Equal(t, "30 days", cert(30*24*time.Hour).Left)
	assert.Equal(t, LevelWarn, cert(10*24*time.Hour).Level)
	assert.Equal(t, LevelError, cert(3*24*time.Hour).Level)
	assert.Contains(t, cert(3*24*time.Hour).Title, "in 3 days")
	assert.Equal(t, "expired", cert(-time.Hour).Left)
	assert.Equal(t, LevelError, cert(-time.Hour).Level)
}

func TestAvailability(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	// of returns the availability of a check with one bucket of results starting at first.
	of := func(passed, count int, first time.Time) *Availability {
		hist := func(_ state.CheckKey, _ time.Time, size time.Duration) []state.Bucket {
			if count == 0 {
				return nil
			}
			return []state.Bucket{{Start: first.Truncate(size), Count: count, Failures: count - passed}}
		}
		return availabilityFor(hist, state.CheckKey{}, now, availabilitySpan)
	}
	long := now.Add(-25 * time.Hour)

	assert.Nil(t, of(0, 0, long))
	assert.Equal(t, "100%", of(10, 10, long).Percent)
	// Rounded down, so it never shows 100% while something failed.
	assert.Equal(t, "99.9%", of(9999, 10000, long).Percent)
	assert.Equal(t, LevelOK, of(9999, 10000, long).Level)
	assert.Equal(t, LevelWarn, of(98, 100, long).Level)
	assert.Equal(t, LevelError, of(94, 100, long).Level)
	assert.Equal(t, "24h", of(10, 10, long).Span())

	// A history shorter than a day starts at the minute of its first result.
	assert.Equal(t, "2h 10m", of(10, 10, now.Add(-130*time.Minute)).Span())
	assert.Equal(t, "10m", of(10, 10, now.Add(-10*time.Minute)).Span())
}

func TestActivityPage(t *testing.T) {
	t.Parallel()
	d := New(state.NewMemoryStore(0), slog.Default())
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "My Group", Provider: "mock"})
	// Each poll failure and recovery is an event: a page and a half of them.
	for range 75 {
		d.recorder.ResourcesPolled("g", time.Now(), errors.New("boom"))
		d.recorder.ResourcesPolled("g", time.Now(), nil)
	}

	mux := http.NewServeMux()
	d.RegisterRoutes(mux, template.NewEmbedded())
	srv := httptest.NewServer(mux)
	defer srv.Close()
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + path) //nolint:noctx // Test.
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}

	status, page := get("/activity")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, activityPageSize, strings.Count(page, `<li class="event`))
	assert.Contains(t, page, `data-key="event-151-`) // The newest.
	assert.Contains(t, page, `href="/activity?before=52&group="`)

	_, older := get("/activity?before=52")
	assert.Equal(t, 51, strings.Count(older, `<li class="event`))
	assert.Contains(t, older, `data-key="event-1-`)
	assert.NotContains(t, older, "Older →")
	assert.Contains(t, older, "← Newest")

	status, _ = get("/activity?before=nope")
	assert.Equal(t, http.StatusBadRequest, status)

	// Only problems: the 75 failures.
	_, problems := get("/activity?problems=1")
	assert.Equal(t, 75, strings.Count(problems, `<li class="event lvl-warning`))
	assert.Equal(t, 75, strings.Count(problems, `<li class="event`))
	assert.Contains(t, problems, `name="problems" value="1" checked`)

	// A group without events.
	_, none := get("/activity?group=nope")
	assert.Contains(t, none, "No matching events.")
}

// TestActivityPageFiltersOldEvents checks that filtering reads on past events that don't match, to fill a page.
func TestActivityPageFiltersOldEvents(t *testing.T) {
	t.Parallel()
	d := New(state.NewMemoryStore(0), slog.Default())
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "a", DisplayName: "A", Provider: "mock"})
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "b", DisplayName: "B", Provider: "mock"})
	for range 10 {
		d.recorder.ResourcesPolled("a", time.Now(), errors.New("boom"))
		d.recorder.ResourcesPolled("a", time.Now(), nil)
	}
	// More events of the other group than are read at a time.
	for range activityBatch {
		d.recorder.ResourcesPolled("b", time.Now(), errors.New("boom"))
		d.recorder.ResourcesPolled("b", time.Now(), nil)
	}

	req := httptest.NewRequest(http.MethodGet, "/activity?group=a", nil)
	data, err := d.activityData(req)
	require.NoError(t, err)
	assert.Len(t, data.Events, 21) // Started, and 10 failures and recoveries.
	assert.Zero(t, data.Older)
	for _, e := range data.Events {
		assert.Equal(t, "a", e.GroupID)
	}
}

func TestEventMessageParts(t *testing.T) {
	t.Parallel()
	e := state.Event{Message: "Server web-1 became unhealthy.", ServerID: "1", ServerName: "web-1"}
	assert.Equal(t, state.EventMessage{Before: "Server ", Server: "web-1", After: " became unhealthy."}, e.MessageParts())
	assert.Equal(t, state.EventMessage{Before: "Started monitoring."}, state.Event{Message: "Started monitoring."}.MessageParts())
	// A server that isn't in the message.
	e.ServerName = "web-2"
	assert.Equal(t, state.EventMessage{Before: e.Message}, e.MessageParts())
}

func TestFormatSpan(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		45 * time.Second:               "45s",
		130 * time.Second:              "2m 10s",
		5 * time.Minute:                "5m",
		time.Hour:                      "1h",
		23*time.Hour + 59*time.Minute:  "23h 59m",
		24 * time.Hour:                 "24h",
		7 * 24 * time.Hour:             "7d",
		166*time.Hour + 59*time.Minute: "6d 22h",
	} {
		assert.Equal(t, want, formatSpan(d), d.String())
	}
}

// TestCheckCardAtRisk checks that a check that is failing, but not unhealthy yet, is outlined as a warning.
func TestCheckCardAtRisk(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	g := state.Group{ID: "g", DisplayName: "Group", HasResources: true,
		Servers: []state.Server{{ID: "1", Name: "server-1", Status: "healthy", Checks: []state.Check{{
			ID: "health__ipv4", DisplayName: "Health", IPVersion: "ipv4", State: "healthy", Fall: 1, FallThreshold: 3,
			History: []state.Sample{{At: now, OK: false, Error: "boom", State: "healthy", Fall: 1}},
		}}}},
	}
	detail, ok := buildServerDetail(g, "1", nil, chartRanges[0], now)
	require.True(t, ok)
	var panel bytes.Buffer
	require.NoError(t, template.Page[ServerDetail](template.NewEmbedded(), "dashboard").ExecuteBlock(&panel, "server_detail", detail))
	assert.Contains(t, panel.String(), `<div class="detail-check lvl-warn"`)
	assert.Contains(t, panel.String(), `<span class="check-pill">✓ healthy</span>`)
}

func TestAvailabilityPeriod(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, "since start", Availability{Since: now.Add(-40 * time.Second), Until: now}.Period())
	assert.Equal(t, "in the last 3m", Availability{Since: now.Add(-3 * time.Minute), Until: now}.Period())
	assert.Equal(t, "in the last 24h", Availability{Since: now.Add(-24 * time.Hour), Until: now}.Period())
}

// TestBuildPlansLimit checks that only the latest plans are shown, each with its diagram.
func TestBuildPlansLimit(t *testing.T) {
	t.Parallel()
	g := state.Group{ID: "g", Servers: []state.Server{{ID: "1", Name: "server-1"}}}
	start := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for i := range planLimit + 10 {
		g.Plans = append(g.Plans, state.PlanRecord{ID: strconv.Itoa(i), Status: state.PlanExecuted,
			Started: start.Add(time.Duration(i) * time.Minute), Actions: []state.Action{{FloatingIPID: "100", ServerID: "1"}}})
	}
	plans := buildPlans([]state.Group{g})
	require.Len(t, plans, planLimit)
	assert.Equal(t, strconv.Itoa(planLimit+9), plans[0].ID)
	for _, p := range plans {
		assert.NotNil(t, p.Diagram)
	}
}

// TestAvailabilityStartsPrecisely checks that the period of a young history starts at its first 10 seconds, not
// at the start of its first minute.
func TestAvailabilityStartsPrecisely(t *testing.T) {
	t.Parallel()
	store := state.NewMemoryStore(0)
	key := state.CheckKey{GroupID: "g", ServerID: "1", CheckID: "health__ipv4"}
	ctx := context.Background()
	first := time.Date(2026, 1, 2, 12, 0, 50, 0, time.UTC)
	require.NoError(t, store.AddCheckResult(ctx, key, first, true, time.Millisecond))
	hist := func(k state.CheckKey, since time.Time, size time.Duration) []state.Bucket {
		b, _ := store.CheckHistory(ctx, k, since, size)
		return b
	}

	a := availabilityFor(hist, key, first.Add(9*time.Second), availabilitySpan)
	require.NotNil(t, a)
	assert.Equal(t, first, a.Since)
	assert.Equal(t, "since start", a.Period())
}

// TestLongCheckLabels checks that labels that don't fit a graph node at all still render.
func TestLongCheckLabels(t *testing.T) {
	t.Parallel()
	g := state.Group{ID: "g", DisplayName: "Group", HasResources: true, Servers: []state.Server{{
		ID: "1", Name: "server-1", Status: "healthy",
		Checks: []state.Check{{ID: "c", DisplayName: "A check with a long name", IPVersion: "a-very-long-ip-version"}},
	}}}
	assert.NotPanics(t, func() { buildPage([]state.Group{g}, nil, nil, time.Now()) })
}

func TestTruncate(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "abc", truncate("abc", 3))
	assert.Equal(t, "ab…", truncate("abcd", 3))
	assert.Equal(t, "…", truncate("abcd", 1))
	assert.Equal(t, "…", truncate("abcd", 0))
	assert.Equal(t, "…", truncate("abcd", -3))
}

func TestSafeRender(t *testing.T) {
	t.Parallel()
	_, err := safeRender(func() ([]byte, error) { panic("boom") })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
	data, err := safeRender(func() ([]byte, error) { return []byte("ok"), nil })
	require.NoError(t, err)
	assert.Equal(t, "ok", string(data))
}

// panickingStore is a store whose writes panic.
type panickingStore struct{ state.Store }

func (panickingStore) SaveGroup(context.Context, state.Group) error { panic("store broke") }

// TestRecorderDoesNotPanic checks that a panic in the dashboard doesn't reach the monitor that calls the hooks.
func TestRecorderDoesNotPanic(t *testing.T) {
	t.Parallel()
	r := state.NewRecorder(panickingStore{state.NewMemoryStore(0)}, slog.New(slog.DiscardHandler), nil)
	assert.NotPanics(t, func() {
		r.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "Group", Provider: "mock"})
		r.StateUpdated("g", testState("1"))
	})
}

func TestEncodeEventSplitsCarriageReturns(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "event: update\ndata: a\ndata: b\ndata: c\ndata: d\n\n", string(encodeEvent("update", "a\r\nb\rc\nd")))
}

// TestGroupStatusLevel checks that a group with fewer than half of its servers unhealthy is a warning.
func TestGroupStatusLevel(t *testing.T) {
	t.Parallel()
	group := func(healthy, unhealthy int) state.Group {
		g := state.Group{HasResources: true}
		for range healthy {
			g.Servers = append(g.Servers, state.Server{Status: "healthy"})
		}
		for range unhealthy {
			g.Servers = append(g.Servers, state.Server{Status: "unhealthy"})
		}
		return g
	}
	assert.Equal(t, Badge{Level: LevelWarn, Text: "1 unhealthy"}, groupStatus(group(2, 1)))
	assert.Equal(t, LevelError, groupStatus(group(1, 1)).Level) // Half.
	assert.Equal(t, LevelError, groupStatus(group(1, 2)).Level)
	assert.Equal(t, LevelError, groupStatus(group(0, 1)).Level)
}

func TestIncidentsFor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	s := state.Server{Incidents: []state.Incident{
		// Outside the span.
		{Start: now.Add(-9 * 24 * time.Hour), End: now.Add(-8 * 24 * time.Hour)},
		// Starts before the span: only the part within it counts.
		{Start: now.Add(-7*24*time.Hour - time.Hour), End: now.Add(-7*24*time.Hour + 10*time.Minute)},
		{Start: now.Add(-2 * time.Hour), End: now.Add(-2*time.Hour + 4*time.Minute)},
		{Start: now.Add(-time.Minute)},
	}}
	views, summary := incidentsFor(s, now, incidentSpan)
	require.Len(t, views, 3)
	assert.True(t, views[0].Ongoing) // Newest first.
	assert.Equal(t, "1m", views[0].Duration)
	assert.Equal(t, "4m", views[1].Duration)
	assert.Equal(t, "1h 10m", views[2].Duration)
	assert.Equal(t, &IncidentSummary{Count: 3, Down: "15m", Ongoing: true}, summary)
	assert.Equal(t, "3 incidents in the last 7 days · 15m unhealthy", summary.Text())

	views, summary = incidentsFor(state.Server{}, now, incidentSpan)
	assert.Nil(t, views)
	assert.Nil(t, summary)
}

func TestUptimeStrip(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 10, 12, 30, 0, 0, time.UTC)
	store := state.NewMemoryStore(0)
	ctx := context.Background()
	key := state.CheckKey{GroupID: "g", ServerID: "1", CheckID: "health__ipv4"}
	// The current hour: all passed. Two hours ago: one of two failed.
	require.NoError(t, store.AddCheckResult(ctx, key, now.Add(-2*time.Hour), true, time.Millisecond))
	require.NoError(t, store.AddCheckResult(ctx, key, now.Add(-2*time.Hour+time.Minute), false, 0))
	require.NoError(t, store.AddCheckResult(ctx, key, now.Add(-time.Minute), true, time.Millisecond))
	hist := func(k state.CheckKey, since time.Time, size time.Duration) []state.Bucket {
		b, _ := store.CheckHistory(ctx, k, since, size)
		return b
	}

	s := state.Server{ID: "1", Checks: []state.Check{{ID: "health__ipv4"}}}
	strip := uptimeStrip("g", s, hist, now)
	require.Len(t, strip.Cells, 7*24)
	last := strip.Cells[len(strip.Cells)-1]
	assert.Equal(t, now.Truncate(time.Hour), last.Start)
	assert.Equal(t, LevelOK, last.Level)
	assert.Equal(t, "1 of 1 checks passed", last.Title)
	assert.Equal(t, LevelError, strip.Cells[len(strip.Cells)-3].Level)
	assert.Equal(t, LevelUnknown, strip.Cells[0].Level)
	assert.Equal(t, "1,200", thousands(1200))
	assert.Equal(t, "12,345,678", thousands(12345678))
}

// TestSimulate checks what the simulator shows, and that it never changes the monitor's state.
func TestSimulate(t *testing.T) {
	t.Parallel()
	d := New(state.NewMemoryStore(0), slog.New(slog.DiscardHandler))
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "Group", Provider: "mock"})
	// The floating IP is on server-1, the only healthy server.
	monitorState := testState("1")
	d.recorder.StateUpdated("g", monitorState)
	groups, err := d.store.Groups(context.Background())
	require.NoError(t, err)
	s, ok := d.recorder.PlanState("g")
	require.True(t, ok)

	sim := simulate(groups[0], s, nil, nil)
	assert.Empty(t, sim.Moves)
	assert.False(t, sim.Changed)
	assert.Equal(t, "Pick servers to see where their floating IPs would go.", sim.Summary)

	// server-1 fails and server-2 recovers: the floating IP moves to server-2.
	sim = simulate(groups[0], s, map[string]bool{"1": true}, map[string]bool{"2": true})
	require.Len(t, sim.Moves, 1)
	assert.Equal(t, "2", sim.Moves[0].ServerID)
	assert.Equal(t, LevelError, sim.Moves[0].FromLevel)
	assert.Equal(t, LevelOK, sim.Moves[0].ToLevel)
	assert.Equal(t, "1 floating IP would move.", sim.Summary)
	assert.Equal(t, SimulatedServer{ID: "1", Name: "server-1", Level: LevelError, Status: "unhealthy", Was: "healthy"},
		sim.Servers[0])
	require.NotNil(t, sim.Diagram)
	assert.Equal(t, "unhealthy (simulated)", sim.Diagram.Servers[0].Sub)
	assert.Equal(t, "healthy (simulated)", sim.Diagram.Servers[1].Sub)

	// The monitor's state, and the recorder's copy of it, are untouched.
	assert.Equal(t, resource.StatusHealthy, monitorState.Servers["1"].Status())
	assert.Equal(t, resource.StatusUnhealthy, monitorState.Servers["2"].Status())
	again, _ := d.recorder.PlanState("g")
	assert.Same(t, monitorState.Servers["1"], again.Servers["1"])
	assert.Equal(t, resource.StatusHealthy, again.Servers["1"].Status())
	again2 := simulate(groups[0], again, nil, nil)
	assert.Empty(t, again2.Moves)
}

func TestSimulateHandler(t *testing.T) {
	t.Parallel()
	d := New(state.NewMemoryStore(0), slog.New(slog.DiscardHandler))
	d.recorder.GroupStarted(cfgmodel.GroupConfig{ID: "g", DisplayName: "Group", Provider: "mock"})
	mux := http.NewServeMux()
	d.RegisterRoutes(mux, template.NewEmbedded())
	get := func(path string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}

	// Nothing to simulate before the monitor reported the group's resources.
	status, _ := get("/dashboard/simulate?group=g")
	assert.Equal(t, http.StatusNotFound, status)

	d.recorder.StateUpdated("g", testState("1"))
	status, body := get("/dashboard/simulate?group=g&down=1&up=2,nope")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "1 floating IP would move.")
	assert.Contains(t, body, `data-sim-server="1" data-status="healthy" aria-pressed="true"`)
	// The servers in its diagram can be clicked too.
	assert.Contains(t, body, `data-sim-server="2" role="button" tabindex="0"`)

	status, _ = get("/dashboard/simulate?group=nope")
	assert.Equal(t, http.StatusNotFound, status)
}

func TestCompactGraph(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	g := state.Group{ID: "g", DisplayName: "Group", HasResources: true}
	for i := range 8 {
		id := strconv.Itoa(i + 1)
		server := state.Server{ID: id, Name: "server-" + id, Status: "healthy", Location: "fsn1",
			IPv4: "10.0.0." + id, IPv6: "2001:db8::" + id}
		for _, c := range []string{"health", "ready", "origin"} {
			server.Checks = append(server.Checks, state.Check{ID: c + "__ipv4", ConfigID: c, DisplayName: c,
				IPVersion: "ipv4", State: "healthy", LastRun: now, LastDuration: time.Millisecond,
				History: []state.Sample{{At: now, OK: true, Duration: time.Millisecond, State: "healthy"}}})
		}
		g.Servers = append(g.Servers, server)
		for _, v := range []string{"v4", "v6"} {
			g.FloatingIPs = append(g.FloatingIPs, state.FloatingIP{ID: v + id, Name: "fip-" + v + "-" + id,
				IP: "192.0.2." + id, TargetID: id})
		}
	}
	page := buildPage([]state.Group{g}, nil, nil, now)
	full, compact := page.Groups[0].Graph, page.Groups[0].CompactGraph

	assert.True(t, compact.Compact)
	assert.Len(t, compact.Servers, 8)
	assert.Len(t, compact.FloatingIPs, 16)
	assert.Len(t, compact.Edges, len(full.Edges))
	assert.Less(t, compact.Height*5, full.Height*3, "compact %d, full %d", compact.Height, full.Height)
	for _, s := range compact.Servers {
		assert.Equal(t, compactServerHead+3*compactRowHeight+compactServerPad, s.H)
		assert.Equal(t, "server-"+s.Server.ID+" · fsn1 · 10.0.0."+s.Server.ID+" · 2001:db8::"+s.Server.ID, s.Title)
		require.Len(t, s.Rows, 3)
		run := s.Rows[0].Checks[0]
		assert.Equal(t, "v4", run.Label)
		// A single run gets the whole row.
		assert.Equal(t, compactRunsEnd-8, run.Strip.X)
	}

	// The IPv4 and IPv6 runs of a check share a row, side by side.
	dual := compactServerNode(ServerView{Server: state.Server{Name: "s"}, Checks: []CheckView{
		{Check: state.Check{ID: "health__ipv4", ConfigID: "health", DisplayName: "Health", IPVersion: "ipv4"}},
		{Check: state.Check{ID: "ready__ipv4", ConfigID: "ready", DisplayName: "Ready", IPVersion: "ipv4"}},
		{Check: state.Check{ID: "health__ipv6", ConfigID: "health", DisplayName: "Health", IPVersion: "ipv6"}},
	}})
	require.Len(t, dual.Rows, 2)
	assert.Equal(t, "Health", dual.Rows[0].Label)
	require.Len(t, dual.Rows[0].Checks, 2)
	v4, v6 := dual.Rows[0].Checks[0], dual.Rows[0].Checks[1]
	assert.Equal(t, []string{"v4", "v6"}, []string{v4.Label, v6.Label})
	assert.Equal(t, v4.CY, v6.CY)
	assert.Less(t, v4.Strip.X, v6.CX)
	assert.LessOrEqual(t, v6.Strip.X, compactRunsEnd)
	// The oldest bubble of a run is right of its IP version.
	assert.Greater(t, v6.Strip.X-(v6.Strip.Max-1)*v6.Strip.Step, v6.CX+compactRunLabelGap-8)
	assert.Equal(t, "Ready", dual.Rows[1].Label)

	var out bytes.Buffer
	require.NoError(t, template.Page[PageData](template.NewEmbedded(), "dashboard").ExecuteTemplate(&out, page))
	html := out.String()
	assert.Contains(t, html, `<div class="view-compact">`)
	assert.Contains(t, html, `data-set-mode="compact"`)
	assert.Contains(t, html, `<svg class="graph graph-compact"`)
	// Check results ping the dots in the compact graph too, and its bubbles are drawn by the script.
	assert.Contains(t, html, `r="3" data-check="g/1/health__ipv4">`)
	assert.Contains(t, html, `<g class="g-strip" data-key="strip-g/1/health__ipv4" transform="translate(462 33)" data-draw="bubbles" data-step="6" data-max="50" data-r="2">`)

	// The results for tooltips are in every view.
	out.Reset()
	require.NoError(t, template.Page[PageData](template.NewEmbedded(), "dashboard").ExecuteBlock(&out, "dashboard",
		page.ForView(ViewCompact)))
	assert.Contains(t, out.String(), `data-results-for="g/1/health__ipv4"`)
	assert.Contains(t, out.String(), `<div class="view-list" data-omitted></div>`)
}
