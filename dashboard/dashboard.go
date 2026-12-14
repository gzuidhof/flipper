// Package dashboard records what flipper is doing and serves it as a live status page.
//
// A Recorder implements monitor.Hooks and writes group snapshots and events to a Store. The HTTP handlers read
// from that Store, and push a fresh render to open pages over server-sent events whenever something changes.
package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
	"github.com/gzuidhof/flipper/monitor"
	"github.com/gzuidhof/flipper/view/template"
)

const (
	// eventLimit is the number of events shown on the page.
	eventLimit = 100
	// minRenderInterval limits how often a render is pushed to a page, changes in between are coalesced.
	minRenderInterval = time.Second
	// keepaliveInterval is how often a "ping" event is sent, so proxies don't close idle streams and the page can
	// tell a stream that silently died from a quiet one.
	keepaliveInterval = 15 * time.Second
	// streamWriteTimeout is how long a write to a page's stream may take.
	streamWriteTimeout = 10 * time.Second
)

// Dashboard ties the recorder, the store and the HTTP handlers together.
type Dashboard struct {
	store    state.Store
	hub      *hub
	recorder *state.Recorder
	logger   *slog.Logger
}

// New creates a dashboard backed by the given store.
func New(store state.Store, logger *slog.Logger) *Dashboard {
	h := newHub(minRenderInterval)
	return &Dashboard{
		store:    store,
		hub:      h,
		recorder: state.NewRecorder(store, logger, h),
		logger:   logger,
	}
}

// Hooks returns the hooks to pass to the monitor so the dashboard sees what it does.
//
//nolint:ireturn // The monitor takes an interface.
func (d *Dashboard) Hooks() monitor.Hooks {
	return d.recorder
}

// RegisterRoutes registers the dashboard page, a JSON state endpoint and the live update stream.
func (d *Dashboard) RegisterRoutes(mux *http.ServeMux, engine *template.Engine) {
	page := template.Page[PageData](engine, "dashboard")
	d.hub.setRender(func(views []string) (map[string][]byte, error) {
		frames, err := safeRender(func() (map[string][]byte, error) {
			return d.renderUpdates(context.Background(), page, views)
		})
		if err != nil {
			d.logger.Error("Dashboard failed to render.", slog.String("error", err.Error()))
		}
		return frames, err
	})
	mux.HandleFunc("GET /{$}", d.handlePage(page))
	mux.HandleFunc("GET /v1/state", d.handleState)
	mux.HandleFunc("GET /v1/state/stream", func(w http.ResponseWriter, r *http.Request) {
		d.stream(w, r, page)
	})
	mux.HandleFunc("GET /activity", d.handleActivity(template.Page[ActivityData](engine, "activity")))
	mux.HandleFunc("GET /dashboard/server", d.handleServerDetail(template.Page[ServerDetail](engine, "dashboard")))
	mux.HandleFunc("GET /dashboard/simulate", d.handleSimulate(template.Page[Simulation](engine, "dashboard")))
}

func (d *Dashboard) handlePage(page template.PageTemplate[PageData]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := d.pageData(r.Context())
		if err == nil {
			err = template.RenderTemplateHTML(page, w, data)
		}
		if err != nil {
			d.internalError(w, err)
		}
	}
}

// handleState serves the groups and the recent events as JSON.
func (d *Dashboard) handleState(w http.ResponseWriter, r *http.Request) {
	groups, events, err := d.load(r.Context())
	if err != nil {
		d.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"groups": groups, "events": events})
}

// handleActivity serves all activity, a page at a time.
func (d *Dashboard) handleActivity(activity template.PageTemplate[ActivityData]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := d.activityData(r)
		var badRequest badRequestError
		if errors.As(err, &badRequest) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err == nil {
			err = template.RenderTemplateHTML(activity, w, data)
		}
		if err != nil {
			d.internalError(w, err)
		}
	}
}

// handleServerDetail serves the details of a server as an HTML fragment for the detail panel.
func (d *Dashboard) handleServerDetail(detail template.PageTemplate[ServerDetail]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		groups, err := d.store.Groups(r.Context())
		if err != nil {
			d.internalError(w, err)
			return
		}
		i := slices.IndexFunc(groups, func(g state.Group) bool { return g.ID == q.Get("group") })
		if i < 0 {
			http.Error(w, "group not found", http.StatusNotFound)
			return
		}
		data, ok := buildServerDetail(groups[i], q.Get("server"), d.history(r.Context()),
			chartRangeByName(q.Get("range")), time.Now())
		if !ok {
			http.Error(w, "server not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := detail.ExecuteBlock(w, "server_detail", data); err != nil {
			d.internalError(w, err)
		}
	}
}

// handleSimulate serves a simulation of a group as an HTML fragment: what Flipper would do with the servers in the
// comma-separated "down" unhealthy and those in "up" healthy.
func (d *Dashboard) handleSimulate(page template.PageTemplate[Simulation]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		groups, err := d.store.Groups(r.Context())
		if err != nil {
			d.internalError(w, err)
			return
		}
		i := slices.IndexFunc(groups, func(g state.Group) bool { return g.ID == q.Get("group") })
		s, ok := d.recorder.PlanState(q.Get("group"))
		if i < 0 || !ok {
			http.Error(w, "group not found", http.StatusNotFound)
			return
		}
		sim := simulate(groups[i], s, idSet(q.Get("down")), idSet(q.Get("up")))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := page.ExecuteBlock(w, "simulation", sim); err != nil {
			d.internalError(w, err)
		}
	}
}

// idSet returns the IDs in a comma-separated list.
func idSet(list string) map[string]bool {
	ids := map[string]bool{}
	for id := range strings.SplitSeq(list, ",") {
		if id != "" {
			ids[id] = true
		}
	}
	return ids
}

// load returns the groups and the recent events.
func (d *Dashboard) load(ctx context.Context) ([]state.Group, []state.Event, error) {
	groups, err := d.store.Groups(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load groups: %w", err)
	}
	events, err := d.store.Events(ctx, 0, eventLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load events: %w", err)
	}
	return groups, events, nil
}

func (d *Dashboard) pageData(ctx context.Context) (PageData, error) {
	groups, events, err := d.load(ctx)
	if err != nil {
		return PageData{}, err
	}
	return buildPage(groups, events, d.history(ctx), time.Now()), nil
}

// renderUpdates renders the dashboard as an "update" event for each of the views, from the same state.
func (d *Dashboard) renderUpdates(ctx context.Context, page template.PageTemplate[PageData], views []string) (
	map[string][]byte, error,
) {
	data, err := d.pageData(ctx)
	if err != nil {
		return nil, err
	}
	frames := make(map[string][]byte, len(views))
	for _, view := range views {
		var buf bytes.Buffer
		if err := page.ExecuteBlock(&buf, "dashboard", data.ForView(view)); err != nil {
			return nil, fmt.Errorf("failed to render dashboard: %w", err)
		}
		frames[view] = encodeEvent("update", buf.String())
	}
	return frames, nil
}

// encodeEvent encodes a server-sent event. A carriage return also ends a line in an event stream, so they are made
// newlines, which the data is split on.
func encodeEvent(event, data string) []byte {
	var msg bytes.Buffer
	msg.WriteString("event: " + event + "\n")
	data = strings.ReplaceAll(strings.ReplaceAll(data, "\r\n", "\n"), "\r", "\n")
	for line := range strings.SplitSeq(data, "\n") {
		msg.WriteString("data: " + line + "\n")
	}
	msg.WriteString("\n")
	return msg.Bytes()
}

// stream sends server-sent events: an "update" with the rendered dashboard on connect and after changes, and a
// "check" for every health check result. The hub renders the updates once for all streams.
func (d *Dashboard) stream(w http.ResponseWriter, r *http.Request, page template.PageTemplate[PageData]) {
	ctx := r.Context()
	rc := http.NewResponseController(w)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	// Updates leave out the views the page doesn't show, it asks for the view it switches to.
	view := viewOf(r.URL.Query().Get("view"))
	sub, unsubscribe := d.hub.subscribe(view)
	defer unsubscribe()

	// Every write gets its own deadline, instead of the server's write timeout which would end the stream: a page
	// that stops reading (but keeps the connection open) is dropped instead of blocking a write forever.
	write := func(data []byte) error {
		if err := rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout)); err != nil {
			return fmt.Errorf("failed to set write deadline: %w", err)
		}
		if _, err := w.Write(data); err != nil {
			return fmt.Errorf("failed to write event: %w", err)
		}
		return rc.Flush() //nolint:wrapcheck // Only logged.
	}

	// The first update is the hub's latest frame if that is up to date, else this stream renders its own.
	// Subscribing first means no change after this render is missed.
	f, ok := d.hub.current(view)
	if !ok {
		f.at = time.Now()
		frames, err := safeRender(func() (map[string][]byte, error) {
			return d.renderUpdates(ctx, page, []string{view})
		})
		f.data = frames[view]
		if err != nil {
			d.logger.ErrorContext(ctx, "Dashboard failed to render.", slog.String("error", err.Error()))
			return
		}
	}
	if err := write(append([]byte("retry: 3000\n\n"), f.data...)); err != nil {
		return
	}
	sent := f.at

	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()

	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			err = write(encodeEvent("ping", "1"))
		case e := <-sub.checks:
			// Check results are sent right away, so the page can show them as they happen.
			data, _ := json.Marshal(newCheckMessage(e)) //nolint:errchkjson // Plain struct, can't fail.
			err = write(encodeEvent("check", string(data)))
		case <-sub.frames:
			// Skip a frame older than what was sent, from a render that started before this stream's own.
			if f := d.hub.latest(view); f.at.After(sent) {
				err = write(f.data)
				sent = f.at
			}
		}
		if err != nil {
			d.logger.DebugContext(ctx, "Dashboard stream closed.", slog.String("error", err.Error()))
			return
		}
	}
}

func (d *Dashboard) internalError(w http.ResponseWriter, err error) {
	d.logger.Error("Dashboard request failed.", slog.String("error", err.Error()))
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// checkMessage is a check result as the page receives it, to show the check happening.
type checkMessage struct {
	// Key identifies the check on the page, see checkKey.
	Key     string    `json:"key"`
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Latency string    `json:"latency"`
	Error   string    `json:"error,omitempty"`
}

func newCheckMessage(e state.CheckEvent) checkMessage {
	return checkMessage{
		Key: checkKey(e.GroupID, e.ServerID, e.CheckID), At: e.At, OK: e.OK,
		Latency: formatLatency(e.Duration), Error: e.Error,
	}
}

// history returns a function that loads check history from the store, logging errors.
func (d *Dashboard) history(ctx context.Context) historyFunc {
	return func(key state.CheckKey, since time.Time, size time.Duration) []state.Bucket {
		buckets, err := d.store.CheckHistory(ctx, key, since, size)
		if err != nil {
			d.logger.ErrorContext(ctx, "Dashboard failed to load check history.", slog.String("error", err.Error()))
		}
		return buckets
	}
}

// activityPageSize is the number of events on a page of the activity page.
const activityPageSize = 100

// ActivityData is a page of the activity page.
type ActivityData struct {
	Events []state.Event
	// Before is the sequence number the page starts before, 0 for the newest events.
	Before uint64
	// Older is the sequence number to start the next (older) page before, 0 if there are no older events.
	Older uint64
	// Group and Problems filter the events: only those of the group (if not empty), only warnings and errors.
	Group    string
	Problems bool
	// Groups are the groups to filter on.
	Groups []GroupOption
}

// GroupOption is a group to filter on.
type GroupOption struct {
	ID   string
	Name string
}

// activityBatch is the number of events read at a time while filtering the activity page.
const activityBatch = 500

func (d *Dashboard) activityData(r *http.Request) (ActivityData, error) {
	var data ActivityData
	if before := r.URL.Query().Get("before"); before != "" {
		seq, err := strconv.ParseUint(before, 10, 64)
		if err != nil {
			return data, badRequestError{fmt.Sprintf("invalid before %q", before)}
		}
		data.Before = seq
	}
	data.Group = r.URL.Query().Get("group")
	data.Problems = r.URL.Query().Get("problems") != ""
	groups, err := d.store.Groups(r.Context())
	if err != nil {
		return data, fmt.Errorf("failed to load groups: %w", err)
	}
	for _, g := range groups {
		data.Groups = append(data.Groups, GroupOption{ID: g.ID, Name: g.DisplayName})
	}

	// One more than a page, to tell whether there are older events. With a filter, events are read in batches
	// until there are enough that match.
	var events []state.Event
	for before := data.Before; len(events) <= activityPageSize; {
		batch, err := d.store.Events(r.Context(), before, activityBatch)
		if err != nil {
			return data, fmt.Errorf("failed to load events: %w", err)
		}
		for _, e := range batch {
			if (data.Group == "" || e.GroupID == data.Group) && (!data.Problems || e.IsProblem()) {
				events = append(events, e)
			}
		}
		if len(batch) < activityBatch {
			break
		}
		before = batch[len(batch)-1].Seq
	}
	if len(events) > activityPageSize {
		events = events[:activityPageSize]
		data.Older = events[len(events)-1].Seq
	}
	data.Events = events
	return data, nil
}

// badRequestError is an error in a request.
type badRequestError struct{ msg string }

func (e badRequestError) Error() string { return e.msg }
