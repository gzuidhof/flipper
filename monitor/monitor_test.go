package monitor

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/notification"
	"github.com/gzuidhof/flipper/provider/mock"
	"github.com/gzuidhof/flipper/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMonitorWatch_BlocksUntilContextCancelled(t *testing.T) {
	t.Parallel()

	provider := mock.NewProvider()
	provider.Servers = append(provider.Servers, resource.Server{
		Provider:   resource.ProviderNameMock,
		ServerName: "mock-server",
		MockID:     1,
	})

	cfg := cfgmodel.GroupConfig{
		ID:           "test-group",
		DisplayName:  "Test Group",
		Provider:     "mock",
		PollInterval: 100 * time.Millisecond,
	}

	group := NewGroup(cfg, provider, slog.Default(), &notification.NoopNotifier{})
	m := &Monitor{groups: []*Group{group}}

	ctx, cancel := context.WithCancel(context.Background())

	watchReturned := make(chan struct{})
	go func() {
		_ = m.Watch(ctx)
		close(watchReturned)
	}()

	// Watch should not return before context is cancelled.
	time.Sleep(50 * time.Millisecond)
	select {
	case <-watchReturned:
		t.Fatal("Watch() returned before context was cancelled")
	default:
	}

	cancel()

	select {
	case <-watchReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch() did not return after context cancellation")
	}
}

type failingNotifier struct{}

func (failingNotifier) Notify(context.Context, string) error { return errors.New("webhook 500") }

type notifiedHooks struct {
	NoopHooks
	errs []error
}

func (h *notifiedHooks) Notified(_ string, err error) { h.errs = append(h.errs, err) }

func TestNotificationsAreReported(t *testing.T) {
	t.Parallel()
	cfg := cfgmodel.GroupConfig{ID: "g", DisplayName: "Group", Provider: "mock"}
	group := NewGroup(cfg, mock.NewProvider(), slog.Default(), failingNotifier{})
	hooks := &notifiedHooks{}
	group.setHooks(hooks)
	group.setHooks(hooks) // Setting the hooks again doesn't report twice.

	err := group.notifier.Notify(context.Background(), "hello")
	require.Error(t, err)
	assert.Equal(t, []error{err}, hooks.errs)
	// The healthkeeper sends notifications too.
	_ = group.healthkeeper.notifier.Notify(context.Background(), "hello")
	assert.Len(t, hooks.errs, 2)
}
