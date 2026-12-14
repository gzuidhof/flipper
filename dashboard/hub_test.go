package dashboard

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func waitFrame(t *testing.T, sub *subscription) {
	t.Helper()
	select {
	case <-sub.frames:
	case <-time.After(5 * time.Second):
		t.Fatal("no frame")
	}
}

func renderViews(views []string) map[string][]byte {
	frames := map[string][]byte{}
	for _, v := range views {
		frames[v] = []byte("frame " + v)
	}
	return frames
}

// TestHubRendersOnceForAllSubscribers checks that changes are rendered once and shared by every subscriber, with
// changes in quick succession coalesced into one render.
func TestHubRendersOnceForAllSubscribers(t *testing.T) {
	t.Parallel()
	h := newHub(50 * time.Millisecond)
	var renders atomic.Int32
	h.setRender(func(views []string) (map[string][]byte, error) {
		renders.Add(1)
		return renderViews(views), nil
	})

	// Without subscribers nothing is rendered, and there is no frame for a new subscriber.
	h.Changed()
	time.Sleep(100 * time.Millisecond)
	assert.Zero(t, renders.Load())
	_, ok := h.current(ViewGraph)
	assert.False(t, ok)

	a, unsubscribeA := h.subscribe(ViewGraph)
	defer unsubscribeA()
	b, unsubscribeB := h.subscribe(ViewGraph)
	defer unsubscribeB()

	for range 5 {
		h.Changed()
	}
	waitFrame(t, a)
	waitFrame(t, b)
	assert.Equal(t, int32(1), renders.Load())
	f, ok := h.current(ViewGraph)
	require.True(t, ok)
	assert.Equal(t, "frame graph", string(f.data))

	// A change right after a render waits for the interval, and marks the frame as out of date until then.
	h.Changed()
	_, ok = h.current(ViewGraph)
	assert.False(t, ok)
	waitFrame(t, a)
	assert.Equal(t, int32(2), renders.Load())
	assert.GreaterOrEqual(t, h.latest(ViewGraph).at.Sub(f.at), 50*time.Millisecond)
}

// TestHubRendersSubscribedViews checks that only the views with subscribers are rendered, together, and that
// subscribers are only told about frames of their view.
func TestHubRendersSubscribedViews(t *testing.T) {
	t.Parallel()
	h := newHub(10 * time.Millisecond)
	var mu sync.Mutex
	var rendered [][]string
	h.setRender(func(views []string) (map[string][]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		views = slices.Clone(views)
		slices.Sort(views)
		rendered = append(rendered, views)
		return renderViews(views), nil
	})

	graph, unsubscribeGraph := h.subscribe(ViewGraph)
	defer unsubscribeGraph()
	list, unsubscribeList := h.subscribe(ViewList)
	h.Changed()
	waitFrame(t, graph)
	waitFrame(t, list)
	mu.Lock()
	assert.Equal(t, [][]string{{ViewGraph, ViewList}}, rendered)
	mu.Unlock()
	_, ok := h.current(ViewCompact)
	assert.False(t, ok)

	// Without subscribers, the list isn't rendered anymore, and its frame goes out of date.
	unsubscribeList()
	h.Changed()
	waitFrame(t, graph)
	mu.Lock()
	assert.Equal(t, []string{ViewGraph}, rendered[1])
	mu.Unlock()
	_, ok = h.current(ViewList)
	assert.False(t, ok)
	f, ok := h.current(ViewGraph)
	assert.True(t, ok)
	assert.Equal(t, "frame graph", string(f.data))
}
