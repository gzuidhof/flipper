package dashboard

import (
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

// TestHubRendersOnceForAllSubscribers checks that changes are rendered once and shared by every subscriber, with
// changes in quick succession coalesced into one render.
func TestHubRendersOnceForAllSubscribers(t *testing.T) {
	t.Parallel()
	h := newHub(50 * time.Millisecond)
	var renders atomic.Int32
	h.setRender(func() ([]byte, error) {
		renders.Add(1)
		return []byte("frame"), nil
	})

	// Without subscribers nothing is rendered, and there is no frame for a new subscriber.
	h.Changed()
	time.Sleep(100 * time.Millisecond)
	assert.Zero(t, renders.Load())
	_, ok := h.current()
	assert.False(t, ok)

	a, unsubscribeA := h.subscribe()
	defer unsubscribeA()
	b, unsubscribeB := h.subscribe()
	defer unsubscribeB()

	for range 5 {
		h.Changed()
	}
	waitFrame(t, a)
	waitFrame(t, b)
	assert.Equal(t, int32(1), renders.Load())
	f, ok := h.current()
	require.True(t, ok)
	assert.Equal(t, "frame", string(f.data))

	// A change right after a render waits for the interval, and marks the frame as out of date until then.
	h.Changed()
	_, ok = h.current()
	assert.False(t, ok)
	waitFrame(t, a)
	assert.Equal(t, int32(2), renders.Load())
	assert.GreaterOrEqual(t, h.latest().at.Sub(f.at), 50*time.Millisecond)
}
