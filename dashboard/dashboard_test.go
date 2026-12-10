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
	var history []Sample
	for i := range 25 {
		history = append(history, Sample{OK: i != 24, Error: "boom"})
	}

	bubbles := historyBubblesFor(history)
	require.Len(t, bubbles, historyBubbles)
	last := bubbles[len(bubbles)-1]
	assert.Equal(t, serverWidth-14, last.CX)
	assert.False(t, last.OK)
	assert.Contains(t, last.Title, "boom")
	assert.Equal(t, last.CX-historyBubbleStep, bubbles[len(bubbles)-2].CX)
	assert.Empty(t, historyBubblesFor(nil))
}
