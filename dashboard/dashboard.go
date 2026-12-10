// Package dashboard records what flipper is doing and serves it as a live status page.
//
// A Recorder implements monitor.Hooks and writes group snapshots and events to a Store. The HTTP handlers read
// from that Store, and push a fresh render to open pages over server-sent events whenever something changes.
package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/gzuidhof/flipper/dashboard/state"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gzuidhof/flipper/buildinfo"
	"github.com/gzuidhof/flipper/monitor"
	"github.com/gzuidhof/flipper/view/template"
)

const (
	// eventLimit is the number of events shown on the page.
	eventLimit = 100
	// minRenderInterval limits how often a render is pushed to a page, changes in between are coalesced.
	minRenderInterval = time.Second
	// keepaliveInterval is how often a comment is sent on idle streams so proxies don't close them.
	keepaliveInterval = 15 * time.Second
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
	h := newHub()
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

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		data, err := d.pageData(r.Context())
		if err == nil {
			err = template.RenderTemplateHTML(page, w, data)
		}
		if err != nil {
			d.internalError(w, err)
		}
	})

	mux.HandleFunc("GET /v1/state", func(w http.ResponseWriter, r *http.Request) {
		groups, err := d.store.Groups(r.Context())
		if err != nil {
			d.internalError(w, err)
			return
		}
		events, err := d.store.Events(r.Context(), eventLimit)
		if err != nil {
			d.internalError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"groups": groups, "events": events})
	})

	mux.HandleFunc("GET /v1/state/stream", func(w http.ResponseWriter, r *http.Request) {
		d.stream(w, r, page)
	})

	// The details of a server, as an HTML fragment for the detail panel.
	detail := template.Page[ServerDetail](engine, "dashboard")
	mux.HandleFunc("GET /dashboard/server", func(w http.ResponseWriter, r *http.Request) {
		groupID, serverID := r.URL.Query().Get("group"), r.URL.Query().Get("server")
		groups, err := d.store.Groups(r.Context())
		if err != nil {
			d.internalError(w, err)
			return
		}
		for _, g := range groups {
			if g.ID != groupID {
				continue
			}
			rng := chartRanges[0]
			for _, cr := range chartRanges {
				if cr.Name == r.URL.Query().Get("range") {
					rng = cr
				}
			}
			data, ok := buildServerDetail(g, serverID, d.history(r.Context()), rng, time.Now())
			if !ok {
				break
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if err := detail.ExecuteBlock(w, "server_detail", data); err != nil {
				d.internalError(w, err)
			}
			return
		}
		http.Error(w, "server not found", http.StatusNotFound)
	})
}

func (d *Dashboard) pageData(ctx context.Context) (PageData, error) {
	groups, err := d.store.Groups(ctx)
	if err != nil {
		return PageData{}, fmt.Errorf("failed to load groups: %w", err)
	}
	events, err := d.store.Events(ctx, eventLimit)
	if err != nil {
		return PageData{}, fmt.Errorf("failed to load events: %w", err)
	}
	return buildPage(buildinfo.Version(), groups, events, d.history(ctx), time.Now()), nil
}

// stream sends server-sent events: an "update" with the rendered dashboard on connect and after changes, and a
// "check" for every health check result.
func (d *Dashboard) stream(w http.ResponseWriter, r *http.Request, page template.PageTemplate[PageData]) {
	ctx := r.Context()
	rc := http.NewResponseController(w)
	// The server has a write timeout, which would otherwise end the stream.
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		d.logger.WarnContext(ctx, "Dashboard stream can not disable write deadline.", slog.String("error", err.Error()))
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	sub, unsubscribe := d.hub.subscribe()
	defer unsubscribe()

	writeEvent := func(event, data string) error {
		var msg strings.Builder
		msg.WriteString("event: " + event + "\n")
		for line := range strings.SplitSeq(data, "\n") {
			msg.WriteString("data: " + line + "\n")
		}
		msg.WriteString("\n")
		if _, err := w.Write([]byte(msg.String())); err != nil {
			return fmt.Errorf("failed to write event: %w", err)
		}
		return rc.Flush() //nolint:wrapcheck // Only logged.
	}

	buf := &bytes.Buffer{}
	render := func() error {
		buf.Reset()
		data, err := d.pageData(ctx)
		if err != nil {
			return err
		}
		if err := page.ExecuteBlock(buf, "dashboard", data); err != nil {
			return fmt.Errorf("failed to render dashboard: %w", err)
		}
		return writeEvent("update", buf.String())
	}

	if _, err := w.Write([]byte("retry: 3000\n\n")); err != nil {
		return
	}
	if err := render(); err != nil {
		d.logger.DebugContext(ctx, "Dashboard stream closed.", slog.String("error", err.Error()))
		return
	}
	lastRender := time.Now()

	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()

	// renderDue fires when a pending render may be sent, nil if no render is pending.
	var renderDue <-chan time.Time

	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			if _, err = w.Write([]byte(": keepalive\n\n")); err == nil {
				err = rc.Flush()
			}
		case e := <-sub.checks:
			// Check results are sent right away, so the page can show them as they happen.
			data, _ := json.Marshal(newCheckMessage(e)) //nolint:errchkjson // Plain struct, can't fail.
			err = writeEvent("check", string(data))
		case <-sub.changes:
			// Renders are throttled; changes until the render is due are included in it.
			if renderDue == nil {
				renderDue = time.After(max(0, minRenderInterval-time.Since(lastRender)))
			}
		case <-renderDue:
			renderDue = nil
			err = render()
			lastRender = time.Now()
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
