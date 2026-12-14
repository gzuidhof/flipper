package dashboard

import (
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// checkKey identifies a check on the page: "<group ID>/<server ID>/<check ID>".
func checkKey(groupID, serverID, checkID string) string {
	return groupID + "/" + serverID + "/" + checkID
}

// checkEventBuffer is the number of check events buffered per subscriber, more are dropped.
const checkEventBuffer = 64

// subscription receives notifications from the hub.
type subscription struct {
	// frames receives a value when the hub has a new frame. Notifications are coalesced: a subscriber that is busy
	// gets a single notification for any number of frames in the meantime, and sends the latest.
	frames chan struct{}
	// checks receives every check result, unless the subscriber falls too far behind.
	checks chan state.CheckEvent
}

// frame is a render of the dashboard, encoded as a server-sent event, the same for every page.
type frame struct {
	data []byte
	// at is when the render started: it shows the state at that time, or later.
	at time.Time
}

// hub renders the dashboard after changes, once for all subscribers, and fans out check results. It never blocks
// the sender.
type hub struct {
	mu   sync.Mutex
	subs map[*subscription]struct{}

	// render renders a frame, nil until the routes are registered.
	render func() ([]byte, error)
	// interval is the minimum time between the starts of two renders, changes in between are coalesced.
	interval time.Duration
	// frame is the latest render. stale is true if the state changed since it started.
	frame frame
	stale bool
	// pending is true while a render is scheduled or running. lastRender is when the last one started.
	pending    bool
	lastRender time.Time
}

var _ state.Listener = (*hub)(nil)

func newHub(interval time.Duration) *hub {
	return &hub{subs: make(map[*subscription]struct{}), interval: interval, stale: true}
}

// setRender sets the function that renders a frame.
func (h *hub) setRender(render func() ([]byte, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.render = render
	h.stale = true
}

// subscribe returns a new subscription and a function to unsubscribe.
func (h *hub) subscribe() (*subscription, func()) {
	sub := &subscription{
		frames: make(chan struct{}, 1),
		checks: make(chan state.CheckEvent, checkEventBuffer),
	}

	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()

	return sub, func() {
		h.mu.Lock()
		delete(h.subs, sub)
		h.mu.Unlock()
	}
}

// current returns the latest frame, and false if there is none or the state changed since.
func (h *hub) current() (frame, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.frame, h.frame.data != nil && !h.stale && !h.pending
}

// latest returns the latest frame.
func (h *hub) latest() frame {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.frame
}

// Changed schedules a render for the subscribers.
func (h *hub) Changed() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stale = true
	h.schedule()
}

// schedule starts a render once the interval since the last one has passed, unless one is already pending or
// nobody is subscribed. A subscriber renders its first frame itself if the latest one is stale. h.mu must be held.
func (h *hub) schedule() {
	if h.pending || h.render == nil || len(h.subs) == 0 {
		return
	}
	h.pending = true
	time.AfterFunc(max(0, h.interval-time.Since(h.lastRender)), h.renderFrame)
}

func (h *hub) renderFrame() {
	h.mu.Lock()
	render := h.render
	start := time.Now()
	h.stale, h.lastRender = false, start
	h.mu.Unlock()

	data, err := safeRender(render)

	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = false
	if err != nil {
		// The render logs the error. The next change tries again.
		h.stale = true
		return
	}
	h.frame = frame{data: data, at: start}
	for sub := range h.subs {
		select {
		case sub.frames <- struct{}{}:
		default:
		}
	}
	// Changes while rendering.
	if h.stale {
		h.schedule()
	}
}

// safeRender renders, turning a panic into an error: renders run on their own goroutine, where a panic would stop
// all of flipper.
func safeRender(render func() ([]byte, error)) (data []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("render panicked: %v\n%s", r, debug.Stack())
		}
	}()
	return render()
}

// Checked sends the check result to all subscribers, dropping it for subscribers that are behind.
func (h *hub) Checked(e state.CheckEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for sub := range h.subs {
		select {
		case sub.checks <- e:
		default:
		}
	}
}
