package state

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gzuidhof/flipper/checker"
	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/monitor"
	"github.com/gzuidhof/flipper/plan"
	"github.com/gzuidhof/flipper/resource"
)

// historySize is the number of check results kept per check.
const historySize = 40

// planHistorySize is the number of plans kept per group.
const planHistorySize = 100

// Recorder turns what the monitor does into group snapshots and events, and writes them to a Store.
// It implements monitor.Hooks.
type Recorder struct {
	mu sync.Mutex

	store    Store
	logger   *slog.Logger
	listener Listener
	now      func() time.Time

	// groups are the working copies of the group snapshots, written through to the store on every change.
	groups map[string]*Group
	// states are copies of the monitor's latest state of each group, to simulate plans on. The maps are their own,
	// the servers are shared with the monitor: their status is updated atomically, and they must not be changed.
	states map[string]plan.State
}

var _ monitor.Hooks = (*Recorder)(nil)

// NewRecorder creates a recorder that writes to the given store and tells the listener (if not nil) about changes.
func NewRecorder(store Store, logger *slog.Logger, listener Listener) *Recorder {
	if listener == nil {
		listener = noopListener{}
	}
	return &Recorder{
		store:    store,
		logger:   logger,
		listener: listener,
		now:      time.Now,
		groups:   make(map[string]*Group),
		states:   make(map[string]plan.State),
	}
}

// PlanState returns a copy of the monitor's latest state of the group, to simulate plans on, and false if there is
// none yet. Its servers are shared with the monitor: replace them in the copy instead of changing them.
func (r *Recorder) PlanState(groupID string) (plan.State, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.states[groupID]
	if !ok {
		return plan.State{}, false
	}
	return s.Clone(), true
}

// recoverPanic stops a panic in the dashboard from reaching the monitor, which calls the hooks on its own
// goroutines: the dashboard may miss an update, but the monitor keeps watching and failing over.
func (r *Recorder) recoverPanic(hook string) {
	if p := recover(); p != nil {
		r.logger.Error("Dashboard failed to record what the monitor did.", slog.String("hook", hook),
			slog.String("panic", fmt.Sprint(p)), slog.String("stack", string(debug.Stack())))
	}
}

// update runs fn on the working copy of the group (if the group is known) and saves the result.
func (r *Recorder) update(groupID string, fn func(g *Group) []Event) {
	r.mu.Lock()
	defer r.mu.Unlock()

	g, ok := r.groups[groupID]
	if !ok {
		return
	}
	r.save(g, fn(g))
}

func (r *Recorder) save(g *Group, events []Event) {
	ctx := context.Background()
	now := r.now()
	g.UpdatedAt = now

	if err := r.store.SaveGroup(ctx, *g); err != nil {
		r.logger.Error("Dashboard failed to save group.", slog.String("group_id", g.ID), slog.String("error", err.Error()))
	}
	for _, e := range events {
		if e.Time.IsZero() {
			e.Time = now
		}
		e.GroupID, e.GroupName = g.ID, g.DisplayName
		if err := r.store.AppendEvent(ctx, e); err != nil {
			r.logger.Error("Dashboard failed to save event.", slog.String("group_id", g.ID), slog.String("error", err.Error()))
		}
	}
	r.listener.Changed()
}

// GroupStarted registers the group.
func (r *Recorder) GroupStarted(cfg cfgmodel.GroupConfig) {
	defer r.recoverPanic("GroupStarted")
	g := &Group{
		ID:           cfg.ID,
		DisplayName:  cfg.DisplayName,
		Provider:     cfg.Provider,
		ReadOnly:     cfg.ReadOnly,
		PollInterval: cfg.PollIntervalOrDefault(),
		StartedAt:    r.now(),
	}
	for _, c := range cfg.Checks {
		g.CheckConfigs = append(g.CheckConfigs, CheckConfig{
			ID:          c.ID,
			DisplayName: c.DisplayName,
			Type:        c.Type,
			Method:      c.MethodOrDefault(),
			Host:        c.Host,
			Port:        c.PortOrDefault(),
			Path:        c.Path,
			Interval:    c.IntervalOrDefault(),
			Timeout:     c.TimeoutOrDefault(),
			Rise:        c.RiseOrDefault(),
			Fall:        c.FallOrDefault(),
		})
	}

	msg := "Started monitoring."
	if cfg.ReadOnly {
		msg = "Started monitoring in read-only mode, no actions will be taken."
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups[g.ID] = g
	r.save(g, []Event{{Level: LevelInfo, Message: msg}})
}

// ResourcesPolled records the outcome of polling the provider. Only changes between failing and succeeding
// are logged as events.
func (r *Recorder) ResourcesPolled(groupID string, at time.Time, err error) {
	defer r.recoverPanic("ResourcesPolled")
	r.update(groupID, func(g *Group) []Event {
		g.LastPoll = at
		if err != nil {
			wasFailing := g.PollError != ""
			g.PollError = err.Error()
			if wasFailing {
				return nil
			}
			g.PollErrorSince = at
			return []Event{{Time: at, Level: LevelWarning, Message: "Polling the provider failed.", Detail: err.Error()}}
		}
		if g.PollError == "" {
			return nil
		}
		g.PollError, g.PollErrorSince = "", time.Time{}
		return []Event{{Time: at, Level: LevelSuccess, Message: "Polling the provider works again."}}
	})
}

// StateUpdated records the servers and floating IPs in the group, logging what changed.
func (r *Recorder) StateUpdated(groupID string, state plan.State) {
	defer r.recoverPanic("StateUpdated")
	servers := state.ServersAsSlice()
	flips := state.FloatingIPsAsSlice()
	// The monitor keeps changing its state after this call: the copy has its own maps.
	copied := state.Clone()
	defaults := defaultTargets(state)

	r.update(groupID, func(g *Group) []Event {
		r.states[groupID] = copied
		prev := g.Clone()
		g.Servers = make([]Server, 0, len(servers))
		for _, s := range servers {
			srv := serverFromResource(s)
			if old := prev.server(srv.ID); old != nil {
				srv.Checks, srv.Incidents = old.Checks, old.Incidents
			}
			g.Servers = append(g.Servers, srv)
		}
		g.FloatingIPs = make([]FloatingIP, 0, len(flips))
		for _, f := range flips {
			fip := floatingIPFromResource(f)
			fip.DefaultTargetID = defaults[fip.ID]
			g.FloatingIPs = append(g.FloatingIPs, fip)
		}

		if !g.HasResources {
			g.HasResources = true
			return []Event{{Level: LevelInfo, Message: fmt.Sprintf(
				"Watching %d servers and %d floating IPs.", len(g.Servers), len(g.FloatingIPs),
			)}}
		}
		return diffResources(&prev, g)
	})
}

// ServerChecked records a health check result.
func (r *Recorder) ServerChecked(groupID string, update checker.ServerCheckUpdate) {
	defer r.recoverPanic("ServerChecked")
	serverID := update.Server.ID()
	last := update.Result.LastUpdate()
	updates := update.Result.Updates()

	r.update(groupID, func(g *Group) []Event {
		srv := g.server(serverID)
		if srv == nil {
			return nil
		}

		for id, u := range updates {
			c := findOrAddCheck(g, srv, id)
			c.State = string(u.State)
			c.Rise, c.Fall = u.Rise, u.Fall
			c.LastRun, c.LastDuration = u.Timestamp, u.Duration
			c.StatusCode = u.ResultType.StatusCode
			// Failed connections have no certificate, keep the one of the last connection that had one.
			if u.ResultType.TLS.IsTLS {
				c.TLSNotAfter = u.ResultType.TLS.NotAfter
			}
			c.LastError = ""
			if u.ResultType.Error != nil {
				c.LastError = u.ResultType.Error.Error()
			}
			if id == last.ID {
				c.History = append(c.History, Sample{
					At: u.Timestamp, OK: u.ResultType.Healthy(), Duration: u.Duration,
					StatusCode: c.StatusCode, Error: c.LastError, State: c.State, Rise: u.Rise, Fall: u.Fall,
				})
				if over := len(c.History) - historySize; over > 0 {
					c.History = slices.Delete(c.History, 0, over)
				}
				key := CheckKey{GroupID: g.ID, ServerID: srv.ID, CheckID: id}
				if err := r.store.AddCheckResult(context.Background(), key, u.Timestamp, u.ResultType.Healthy(), u.Duration); err != nil {
					r.logger.Error("Dashboard failed to save check result.", slog.String("error", err.Error()))
				}
				r.listener.Checked(CheckEvent{
					GroupID: g.ID, ServerID: srv.ID, CheckID: id, At: u.Timestamp, OK: u.ResultType.Healthy(),
					Duration: u.Duration, Error: c.LastError,
				})
			}
		}

		srv.Status = string(update.ServerState.Status)
		if !update.ServerStateChanged {
			return nil
		}
		srv.StatusSince = cmp.Or(update.ServerState.LastUpdated, r.now())

		switch {
		case update.ServerState.Status == resource.StatusUnhealthy:
			var failing []string
			for _, c := range srv.Checks {
				if c.State == string(checker.StateUnhealthy) {
					name := c.DisplayName
					if c.IPVersion != "" {
						name += " (" + c.IPVersion + ")"
					}
					failing = append(failing, name+": "+c.LastError)
				}
			}
			srv.startIncident(srv.StatusSince, failing)
			return []Event{{Level: LevelError, Message: fmt.Sprintf("Server %s became unhealthy.", srv.Name),
				Detail: strings.Join(failing, "\n"), ServerID: srv.ID, ServerName: srv.Name}}
		case update.ServerState.Status == resource.StatusHealthy &&
			update.PreviousServerState.Status == resource.StatusUnhealthy:
			srv.endIncident(srv.StatusSince)
			return []Event{{Level: LevelSuccess, Message: fmt.Sprintf("Server %s became healthy again.", srv.Name),
				ServerID: srv.ID, ServerName: srv.Name}}
		case update.ServerState.Status == resource.StatusHealthy:
			// Healthy after its status was unknown (e.g. its checker was replaced): an incident still open ends.
			srv.endIncident(srv.StatusSince)
			return []Event{{Level: LevelInfo, Message: fmt.Sprintf("Server %s is healthy.", srv.Name),
				ServerID: srv.ID, ServerName: srv.Name}}
		default:
			return nil
		}
	})
}

// PlanComputed records the reassignments the monitor currently wants to make.
func (r *Recorder) PlanComputed(groupID string, p plan.Plan) {
	defer r.recoverPanic("PlanComputed")
	r.update(groupID, func(g *Group) []Event {
		g.PendingActions = resolveActions(g, p)
		return nil
	})
}

// Notified records whether a notification could be sent. Only changes between failing and succeeding are logged
// as events.
func (r *Recorder) Notified(groupID string, err error) {
	defer r.recoverPanic("Notified")
	now := r.now()
	r.update(groupID, func(g *Group) []Event {
		if err != nil {
			wasFailing := g.NotifyError != ""
			g.NotifyError = err.Error()
			if wasFailing {
				return nil
			}
			g.NotifyErrorSince = now
			return []Event{{Level: LevelWarning, Message: "Sending a notification failed.", Detail: err.Error()}}
		}
		if g.NotifyError == "" {
			return nil
		}
		g.NotifyError, g.NotifyErrorSince = "", time.Time{}
		return []Event{{Level: LevelSuccess, Message: "Notifications are sent again."}}
	})
}

// PlanStarted records a plan that starts executing.
func (r *Recorder) PlanStarted(groupID string, p plan.Plan) {
	defer r.recoverPanic("PlanStarted")
	r.update(groupID, func(g *Group) []Event {
		g.Plans = append(g.Plans, PlanRecord{
			ID: p.ID.String(), Status: PlanExecuting, Started: r.now(), Actions: resolveActions(g, p),
		})
		if over := len(g.Plans) - planHistorySize; over > 0 {
			g.Plans = slices.Delete(g.Plans, 0, over)
		}
		return nil
	})
}

// PlanExecuted records the outcome of a plan.
func (r *Recorder) PlanExecuted(groupID string, p plan.Plan, started time.Time, err error) {
	defer r.recoverPanic("PlanExecuted")
	r.update(groupID, func(g *Group) []Event {
		rec := g.plan(p.ID.String())
		if rec == nil {
			// The start was not recorded, e.g. because the group started in between.
			g.Plans = append(g.Plans, PlanRecord{ID: p.ID.String(), Started: started, Actions: resolveActions(g, p)})
			rec = &g.Plans[len(g.Plans)-1]
		}
		rec.Duration = r.now().Sub(started)
		rec.Status = PlanExecuted

		lines := make([]string, 0, len(rec.Actions))
		for _, a := range rec.Actions {
			lines = append(lines, a.String())
		}
		if err != nil {
			rec.Status, rec.Error = PlanFailed, err.Error()
			return []Event{{Level: LevelError, Message: "Failed to execute plan.",
				Detail: strings.Join(append(lines, "Error: "+err.Error()), "\n")}}
		}
		// The executed plan is no longer pending; the next check result computes a new one.
		g.PendingActions = nil
		return []Event{{Level: LevelSuccess, Message: fmt.Sprintf("Executed plan, reassigned %d floating IPs.",
			len(rec.Actions)), Detail: strings.Join(lines, "\n")}}
	})
}

// String describes the action.
func (a Action) String() string {
	from := a.FromServerName
	if from == "" {
		from = "unassigned"
	}
	return fmt.Sprintf("%s (%s): %s → %s", a.FloatingIPName, a.IP, from, a.ServerName)
}

// ResolveActions describes the actions of a plan for the group, with the names of what they move.
func (g Group) ResolveActions(p plan.Plan) []Action {
	return resolveActions(&g, p)
}

func resolveActions(g *Group, p plan.Plan) []Action {
	actions := make([]Action, 0, len(p.Actions))
	for _, pa := range p.Actions {
		a := Action{FloatingIPID: pa.FloatingIPID, FloatingIPName: pa.FloatingIPID,
			ServerID: pa.ServerID, ServerName: g.ServerName(pa.ServerID)}
		if f := g.floatingIP(pa.FloatingIPID); f != nil {
			a.FloatingIPName, a.IP = f.Name, f.IP
			a.FromServerID, a.FromServerName = f.TargetID, g.ServerName(f.TargetID)
		}
		actions = append(actions, a)
	}
	return actions
}

func findOrAddCheck(g *Group, srv *Server, id string) *Check {
	for i := range srv.Checks {
		if srv.Checks[i].ID == id {
			return &srv.Checks[i]
		}
	}

	// Checks are run once per IP version, with the version appended to the configured ID. The configured ID may
	// contain "__" itself.
	configID, ipVersion := splitCheckID(id)
	c := Check{ID: id, ConfigID: configID, DisplayName: configID, IPVersion: ipVersion}
	if cfg := g.CheckConfig(configID); cfg != nil {
		c.DisplayName = cfg.DisplayName
		c.RiseThreshold, c.FallThreshold = cfg.Rise, cfg.Fall
	}
	srv.Checks = append(srv.Checks, c)
	slices.SortFunc(srv.Checks, func(a, b Check) int { return cmp.Compare(a.ID, b.ID) })

	for i := range srv.Checks {
		if srv.Checks[i].ID == id {
			return &srv.Checks[i]
		}
	}
	panic("unreachable")
}

// splitCheckID splits the ID of a check run into the ID of its configuration and the IP version it checks, e.g.
// "health__ipv4" into "health" and "ipv4".
func splitCheckID(id string) (configID, ipVersion string) {
	for _, v := range []string{"ipv4", "ipv6"} {
		if configID, ok := strings.CutSuffix(id, "__"+v); ok {
			return configID, v
		}
	}
	return id, ""
}

func serverFromResource(s *resource.WithStatus[resource.Server]) Server {
	st := s.State()
	srv := Server{
		ID:            s.Resource.ID(),
		Name:          s.Resource.Name(),
		URL:           s.Resource.URL,
		Location:      s.Resource.Location,
		NetworkZone:   s.Resource.NetworkZone,
		ResourceIndex: s.Resource.ResourceIndex,
		Status:        string(st.Status),
		StatusSince:   st.LastUpdated,
	}
	if ip := s.Resource.PublicIPv4; ip.IsValid() && !ip.IsUnspecified() {
		srv.IPv4 = ip.String()
	}
	if ip := s.Resource.PublicIPv6; ip.IsValid() && !ip.IsUnspecified() {
		srv.IPv6 = ip.String()
	}
	return srv
}

func floatingIPFromResource(f resource.FloatingIP) FloatingIP {
	return FloatingIP{
		ID:            f.ID(),
		Name:          f.Name(),
		IP:            f.IP.String(),
		URL:           f.URL,
		Location:      f.Location,
		NetworkZone:   f.NetworkZone,
		ResourceIndex: f.ResourceIndex,
		TargetID:      f.CurrentTarget,
	}
}

// diffResources returns events describing how the resources changed from prev to g.
func diffResources(prev, g *Group) []Event {
	var events []Event
	for _, s := range g.Servers {
		if prev.server(s.ID) == nil {
			events = append(events, Event{Level: LevelInfo, Message: fmt.Sprintf("Server %s was added.", s.Name),
				ServerID: s.ID, ServerName: s.Name})
		}
	}
	for _, s := range prev.Servers {
		if g.server(s.ID) == nil {
			events = append(events, Event{Level: LevelWarning, Message: fmt.Sprintf("Server %s was removed.", s.Name)})
		}
	}
	for _, f := range g.FloatingIPs {
		old := prev.floatingIP(f.ID)
		switch {
		case old == nil:
			events = append(events, Event{Level: LevelInfo,
				Message: fmt.Sprintf("Floating IP %s (%s) was added.", f.Name, f.IP)})
		case old.TargetID != f.TargetID:
			from, to := prev.ServerName(old.TargetID), g.ServerName(f.TargetID)
			events = append(events, Event{Level: LevelInfo,
				Message: fmt.Sprintf("Floating IP %s (%s) now points at %s, was %s.",
					f.Name, f.IP, cmp.Or(to, "nothing"), cmp.Or(from, "unassigned"))})
		}
	}
	for _, f := range prev.FloatingIPs {
		if g.floatingIP(f.ID) == nil {
			events = append(events, Event{Level: LevelWarning,
				Message: fmt.Sprintf("Floating IP %s (%s) was removed.", f.Name, f.IP)})
		}
	}
	return events
}
