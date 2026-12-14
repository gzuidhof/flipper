package monitor

import (
	"context"
	"time"

	"github.com/gzuidhof/flipper/checker"
	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/notification"
	"github.com/gzuidhof/flipper/plan"
)

// Hooks lets other packages observe what the monitor is doing, for example to show it on a status page.
//
// Methods are called synchronously from the monitor's goroutines, so they must be fast and must not block.
// Arguments must not be retained or modified after the call returns: copy what you need.
type Hooks interface {
	// GroupStarted is called when a group starts monitoring.
	GroupStarted(cfg cfgmodel.GroupConfig)
	// ResourcesPolled is called after every attempt to poll the provider for the group's resources.
	ResourcesPolled(groupID string, at time.Time, err error)
	// StateUpdated is called when the set of resources in the group changed.
	StateUpdated(groupID string, state plan.State)
	// ServerChecked is called on every health check result for a server.
	ServerChecked(groupID string, update checker.ServerCheckUpdate)
	// PlanComputed is called with the plan the healthkeeper wants applied after a health check result.
	// An empty plan means every floating IP is where it should be.
	PlanComputed(groupID string, p plan.Plan)
	// Notified is called after the monitor tried to send a notification, err is nil if it was sent.
	Notified(groupID string, err error)
	// PlanStarted is called right before a plan is executed.
	PlanStarted(groupID string, p plan.Plan)
	// PlanExecuted is called after a plan was executed, err is nil if it succeeded.
	PlanExecuted(groupID string, p plan.Plan, started time.Time, err error)
}

// NoopHooks is a Hooks implementation that does nothing.
type NoopHooks struct{}

var _ Hooks = NoopHooks{}

// GroupStarted does nothing.
func (NoopHooks) GroupStarted(cfgmodel.GroupConfig) {}

// ResourcesPolled does nothing.
func (NoopHooks) ResourcesPolled(string, time.Time, error) {}

// StateUpdated does nothing.
func (NoopHooks) StateUpdated(string, plan.State) {}

// ServerChecked does nothing.
func (NoopHooks) ServerChecked(string, checker.ServerCheckUpdate) {}

// PlanComputed does nothing.
func (NoopHooks) PlanComputed(string, plan.Plan) {}

// Notified does nothing.
func (NoopHooks) Notified(string, error) {}

// PlanStarted does nothing.
func (NoopHooks) PlanStarted(string, plan.Plan) {}

// PlanExecuted does nothing.
func (NoopHooks) PlanExecuted(string, plan.Plan, time.Time, error) {}

// Option is a functional option for the monitor.
type Option func(m *Monitor)

// WithHooks sets the hooks that are called as the monitor does its work. Nil means no hooks.
func WithHooks(h Hooks) Option {
	if h == nil {
		h = NoopHooks{}
	}
	return func(m *Monitor) {
		for _, g := range m.groups {
			g.setHooks(h)
		}
	}
}

// hookedNotifier tells the hooks whether notifications could be sent.
type hookedNotifier struct {
	next    notification.Notifier
	hooks   Hooks
	groupID string
}

// Notify sends the notification and tells the hooks how it went.
func (n hookedNotifier) Notify(ctx context.Context, message string) error {
	err := n.next.Notify(ctx, message)
	n.hooks.Notified(n.groupID, err)
	return err //nolint:wrapcheck // Passed on as is.
}
