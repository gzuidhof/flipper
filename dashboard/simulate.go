package dashboard

import (
	"github.com/gzuidhof/flipper/dashboard/state"
	"github.com/gzuidhof/flipper/plan"
	"github.com/gzuidhof/flipper/resource"
)

// Simulation is what Flipper would do if some servers changed health: the plan its planner makes for the group's
// current state with those servers marked as unhealthy (down) or healthy (up). Nothing is changed.
type Simulation struct {
	GroupID string
	Servers []SimulatedServer
	// Moves are the floating IPs that would move, Diagram draws them (nil without moves).
	Moves   []PlanActionView
	Diagram *PlanDiagram
	// Changed is true if any server's health is simulated.
	Changed bool
	// Summary says what would happen, e.g. "2 floating IPs would move.".
	Summary string
}

// SimulatedServer is a server in a simulation, with the health it is simulated with.
type SimulatedServer struct {
	ID    string
	Name  string
	Level Level
	// Status is the simulated status, Was the current one if it differs.
	Status string
	Was    string
}

// simulate runs the planner on a copy of the group's planner state s, with the servers in down unhealthy and those
// in up healthy. The servers of s are shared with the monitor: changed ones are replaced in the copy, never changed.
func simulate(g state.Group, s plan.State, down, up map[string]bool) Simulation {
	sim := s.Clone()
	simulated := map[string]resource.Status{}
	for id, server := range sim.Servers {
		var status resource.Status
		switch {
		case down[id]:
			status = resource.StatusUnhealthy
		case up[id]:
			status = resource.StatusHealthy
		default:
			continue
		}
		if server.Status() != status {
			sim.Servers[id] = resource.NewWithStatus(server.Resource, resource.State{Status: status})
			simulated[id] = status
		}
	}

	// The group as it would be, to draw it.
	g = g.Clone()
	view := Simulation{GroupID: g.ID, Changed: len(simulated) > 0}
	for i := range g.Servers {
		srv := &g.Servers[i]
		ss := SimulatedServer{ID: srv.ID, Name: srv.Name, Status: srv.Status}
		if status, ok := simulated[srv.ID]; ok {
			ss.Was, ss.Status = srv.Status, string(status)
			srv.Status = string(status)
		}
		ss.Level = statusLevel(ss.Status)
		view.Servers = append(view.Servers, ss)
	}

	p := plan.New(sim)
	levels := map[string]Level{}
	for _, srv := range g.Servers {
		levels[srv.ID] = statusLevel(srv.Status)
	}
	for _, a := range g.ResolveActions(p) {
		view.Moves = append(view.Moves, PlanActionView{Action: a, FromLevel: levels[a.FromServerID], ToLevel: levels[a.ServerID]})
	}
	view.Diagram = buildPlanDiagram(view.Moves, g)
	// The diagram's servers can be clicked to change their health. It says how they are now; the first boxes are the
	// group's servers, in order.
	if view.Diagram != nil {
		view.Diagram.Simulated = true
		for i := range min(len(view.Diagram.Servers), len(g.Servers)) {
			if status, ok := simulated[g.Servers[i].ID]; ok {
				view.Diagram.Servers[i].Sub = string(status) + " (simulated)"
			}
		}
	}
	switch {
	case len(view.Moves) > 0 && view.Changed:
		view.Summary = plural(len(view.Moves), "floating IP") + " would move."
	case len(view.Moves) > 0:
		view.Summary = "Even as things are, Flipper wants to move " + plural(len(view.Moves), "floating IP") + "."
	case view.Changed:
		view.Summary = "No floating IPs would move."
	default:
		view.Summary = "Pick servers to see where their floating IPs would go."
	}
	return view
}
