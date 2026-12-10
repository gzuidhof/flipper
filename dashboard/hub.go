package dashboard

import (
	"sync"
	"time"
)

// Listener is told about changes as the recorder sees them.
type Listener interface {
	// Changed is called after the state in the store changed.
	Changed()
	// Checked is called for every health check result, as it happens.
	Checked(e CheckEvent)
}

// CheckEvent is a single health check result, sent to open pages so they can show checks as they happen.
type CheckEvent struct {
	// Key identifies the check on the page: "<group ID>/<server ID>/<check ID>".
	Key      string        `json:"key"`
	At       time.Time     `json:"at"`
	OK       bool          `json:"ok"`
	Duration time.Duration `json:"duration"`
	Latency  string        `json:"latency"`
	Error    string        `json:"error,omitempty"`
}

func checkKey(groupID, serverID, checkID string) string {
	return groupID + "/" + serverID + "/" + checkID
}

// checkEventBuffer is the number of check events buffered per subscriber, more are dropped.
const checkEventBuffer = 64

// subscription receives notifications from the hub.
type subscription struct {
	// changes receives a value after changes. Notifications are coalesced: a subscriber that is busy gets a
	// single notification for any number of changes in the meantime.
	changes chan struct{}
	// checks receives every check result, unless the subscriber falls too far behind.
	checks chan CheckEvent
}

// hub fans out notifications to subscribers without ever blocking the sender.
type hub struct {
	mu   sync.Mutex
	subs map[*subscription]struct{}
}

var _ Listener = (*hub)(nil)

func newHub() *hub {
	return &hub{subs: make(map[*subscription]struct{})}
}

// subscribe returns a new subscription and a function to unsubscribe.
func (h *hub) subscribe() (*subscription, func()) {
	sub := &subscription{
		changes: make(chan struct{}, 1),
		checks:  make(chan CheckEvent, checkEventBuffer),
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

// Changed wakes up all subscribers.
func (h *hub) Changed() {
	h.mu.Lock()
	defer h.mu.Unlock()

	for sub := range h.subs {
		select {
		case sub.changes <- struct{}{}:
		default:
		}
	}
}

// Checked sends the check result to all subscribers, dropping it for subscribers that are behind.
func (h *hub) Checked(e CheckEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for sub := range h.subs {
		select {
		case sub.checks <- e:
		default:
		}
	}
}
