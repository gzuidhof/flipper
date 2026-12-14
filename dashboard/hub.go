package dashboard

import (
	"fmt"
	"runtime/debug"
	"slices"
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
	// view is the view of the dashboard the subscriber shows, see viewOf.
	view string
	// frames receives a value when the hub has a new frame for the view. Notifications are coalesced: a subscriber
	// that is busy gets a single notification for any number of frames in the meantime, and sends the latest.
	frames chan struct{}
	// checks receives every check result, unless the subscriber falls too far behind.
	checks chan state.CheckEvent
}

// frame is a render of the dashboard for a view, encoded as a server-sent event, the same for every page that
// shows it.
type frame struct {
	data []byte
	// at is when the render started: it shows the state at that time, or later.
	at time.Time
	// version is the version of the state it shows, see hub.version.
	version uint64
}

// renderFunc renders a frame for each of the views.
type renderFunc func(views []string) (map[string][]byte, error)

// hub renders the dashboard after changes, once for all subscribers of each view, and fans out check results. It
// never blocks the sender.
type hub struct {
	mu   sync.Mutex
	subs map[*subscription]struct{}

	// render renders frames, nil until the routes are registered.
	render renderFunc
	// interval is the minimum time between the starts of two renders, changes in between are coalesced.
	interval time.Duration
	// version counts the changes to the state. frames are the latest renders, by view; one with an older version
	// is out of date.
	version uint64
	frames  map[string]frame
	// pending is true while a render is scheduled or running. lastRender is when the last one started.
	pending    bool
	lastRender time.Time
}

var _ state.Listener = (*hub)(nil)

func newHub(interval time.Duration) *hub {
	return &hub{subs: make(map[*subscription]struct{}), interval: interval, frames: make(map[string]frame)}
}

// setRender sets the function that renders frames.
func (h *hub) setRender(render renderFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.render = render
	h.version++
}

// subscribe returns a new subscription to the frames of a view, and a function to unsubscribe.
func (h *hub) subscribe(view string) (*subscription, func()) {
	sub := &subscription{
		view:   view,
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

// current returns the latest frame of a view, and false if there is none or the state changed since.
func (h *hub) current(view string) (frame, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, ok := h.frames[view]
	return f, ok && f.version == h.version && !h.pending
}

// latest returns the latest frame of a view.
func (h *hub) latest(view string) frame {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.frames[view]
}

// Changed schedules a render for the subscribers.
func (h *hub) Changed() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.version++
	h.schedule()
}

// schedule starts a render once the interval since the last one has passed, unless one is already pending or
// nobody is subscribed. A subscriber renders its first frame itself if the latest one is out of date. h.mu must be
// held.
func (h *hub) schedule() {
	if h.pending || h.render == nil || len(h.subs) == 0 {
		return
	}
	h.pending = true
	time.AfterFunc(max(0, h.interval-time.Since(h.lastRender)), h.renderFrames)
}

// renderFrames renders the views that have subscribers.
func (h *hub) renderFrames() {
	h.mu.Lock()
	render, version := h.render, h.version
	start := time.Now()
	h.lastRender = start
	var views []string
	for sub := range h.subs {
		if !slices.Contains(views, sub.view) {
			views = append(views, sub.view)
		}
	}
	h.mu.Unlock()

	var frames map[string][]byte
	var err error
	if len(views) > 0 {
		frames, err = safeRender(func() (map[string][]byte, error) { return render(views) })
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = false
	if err != nil {
		// The render logs the error. The next change tries again.
		return
	}
	for view, data := range frames {
		h.frames[view] = frame{data: data, at: start, version: version}
	}
	for sub := range h.subs {
		if _, ok := frames[sub.view]; !ok {
			continue
		}
		select {
		case sub.frames <- struct{}{}:
		default:
		}
	}
	// Changes while rendering, or a view that got its first subscriber.
	for sub := range h.subs {
		if f, ok := h.frames[sub.view]; !ok || f.version != h.version {
			h.schedule()
			break
		}
	}
}

// safeRender renders, turning a panic into an error: renders run on their own goroutine, where a panic would stop
// all of flipper.
func safeRender[T any](render func() (T, error)) (data T, err error) {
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
