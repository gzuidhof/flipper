package monitor

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/gzuidhof/flipper/checker"
	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/notification"
	"github.com/gzuidhof/flipper/resource"
	"github.com/stretchr/testify/assert"
)

// TestHealthKeeperStopsWhileSending checks that the healthkeeper stops when its context is cancelled while it is
// trying to hand over a plan that nobody receives, as happens when the group stops during shutdown.
func TestHealthKeeperStopsWhileSending(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	port := ts.Listener.Addr().(*net.TCPAddr).Port //nolint:forcetypeassert // Always TCP.

	cfg := cfgmodel.GroupConfig{
		ID: "group", DisplayName: "Group", Provider: "mock", PlanApplyWithUnkownStatus: true,
		Checks: []cfgmodel.HealthCheckConfig{{
			ID: "health", DisplayName: "Health", Type: "http", Path: "/", Port: port,
			Interval: 5 * time.Millisecond, Timeout: time.Second,
		}},
	}
	hk := NewHealthKeeper(cfg, slog.New(slog.DiscardHandler), nil, &notification.NoopNotifier{})

	// An unassigned floating IP, so every check result produces a plan.
	resources := resource.Group{
		Servers: []resource.Server{{
			Provider: resource.ProviderNameMock, MockID: 1, ServerName: "server-1",
			PublicIPv4: netip.MustParseAddr("127.0.0.1"),
		}},
		FloatingIPs: []resource.FloatingIP{{
			Provider: resource.ProviderNameMock, MockID: 100, FloatingIPName: "fip",
			IP: netip.MustParseAddr("192.0.2.1"),
		}},
	}
	updates := make(chan ResourceUpdate, 1)
	updates <- ResourceUpdate{Sequence: 1, Resources: resources,
		Changeset: resource.NewGroupChangeset(resource.Group{}, resources)}

	ctx, cancel := context.WithCancel(context.Background())
	actions := make(chan HealthKeeperAction) // Nobody receives after the first action.
	stopped := make(chan struct{})
	go func() {
		hk.Start(ctx, updates, actions)
		close(stopped)
	}()

	select {
	case <-actions:
	case <-time.After(5 * time.Second):
		t.Fatal("healthkeeper did not produce a plan")
	}
	// Let it block on handing over the next plan.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("healthkeeper did not stop after its context was cancelled")
	}
}

// TestHealthKeeperForgetsRemovedServers checks that the healthkeeper doesn't keep anything of servers that were
// removed, so it doesn't grow as servers come and go.
func TestHealthKeeperForgetsRemovedServers(t *testing.T) {
	t.Parallel()
	hk := NewHealthKeeper(cfgmodel.GroupConfig{ID: "group"}, slog.New(slog.DiscardHandler), nil,
		&notification.NoopNotifier{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checks := make(chan checker.ServerCheckUpdate, 16)

	var previous resource.Group
	for i := range 5 {
		next := resource.Group{Servers: []resource.Server{{
			Provider: resource.ProviderNameMock, MockID: int64(i + 1), ServerName: fmt.Sprint("server-", i),
		}}}
		hk.updateResourceChanges(ctx, ResourceUpdate{
			Sequence: uint64(i + 1), Resources: next, Changeset: resource.NewGroupChangeset(previous, next),
		}, checks)
		previous = next
	}

	// Only the server that is still there is kept.
	assert.Len(t, hk.serverWatcherCancel, 1)
	assert.Len(t, hk.state.Servers, 1)
}
