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
	// minPushInterval limits how often a render is pushed to a page, changes in between are coalesced.
	minPushInterval = time.Second
	// keepaliveInterval is how often a comment is sent on idle streams so proxies don't close them.
	keepaliveInterval = 15 * time.Second
)

// Dashboard ties the recorder, the store and the HTTP handlers together.
type Dashboard struct {
	store    Store
	hub      *hub
	recorder *Recorder
	logger   *slog.Logger
}

// New creates a dashboard backed by the given store.
func New(store Store, logger *slog.Logger) *Dashboard {
	h := newHub()
	return &Dashboard{
		store:    store,
		hub:      h,
		recorder: NewRecorder(store, logger, h.notify),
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
	return buildPage(buildinfo.Version(), groups, events), nil
}

// stream sends the rendered dashboard as server-sent events, once on connect and again after every change.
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

	changes, unsubscribe := d.hub.subscribe()
	defer unsubscribe()

	buf := &bytes.Buffer{}
	send := func() error {
		buf.Reset()
		data, err := d.pageData(ctx)
		if err != nil {
			return err
		}
		if err := page.ExecuteBlock(buf, "dashboard", data); err != nil {
			return fmt.Errorf("failed to render dashboard: %w", err)
		}
		var msg strings.Builder
		msg.WriteString("event: update\n")
		for line := range strings.SplitSeq(buf.String(), "\n") {
			msg.WriteString("data: " + line + "\n")
		}
		msg.WriteString("\n")
		if _, err := w.Write([]byte(msg.String())); err != nil {
			return fmt.Errorf("failed to write event: %w", err)
		}
		return rc.Flush() //nolint:wrapcheck // Only logged.
	}

	if _, err := w.Write([]byte("retry: 3000\n\n")); err != nil {
		return
	}
	if err := send(); err != nil {
		d.logger.DebugContext(ctx, "Dashboard stream closed.", slog.String("error", err.Error()))
		return
	}
	lastSent := time.Now()

	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		case <-changes:
			if wait := minPushInterval - time.Since(lastSent); wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
			// Changes during the wait are included in this render.
			select {
			case <-changes:
			default:
			}
			if err := send(); err != nil {
				d.logger.DebugContext(ctx, "Dashboard stream closed.", slog.String("error", err.Error()))
				return
			}
			lastSent = time.Now()
		}
	}
}

func (d *Dashboard) internalError(w http.ResponseWriter, err error) {
	d.logger.Error("Dashboard request failed.", slog.String("error", err.Error()))
	http.Error(w, "internal server error", http.StatusInternalServerError)
}
