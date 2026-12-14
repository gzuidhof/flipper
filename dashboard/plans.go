package dashboard

import (
	"cmp"
	"slices"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// planLimit is the number of plans shown in the activity log.
const planLimit = 30

// PlanView is a plan prepared for display: a pending plan the monitor wants to execute, or one it executed.
type PlanView struct {
	// Key identifies the plan on the page.
	Key       string
	ID        string
	GroupID   string
	GroupName string
	// Status is "pending", "read-only", "executing", "executed" or "failed".
	Status   string
	Label    string
	Level    Level
	Started  time.Time
	Duration string
	Error    string
	Actions  []PlanActionView
	// Diagram draws the plan, shown when the plan is expanded.
	Diagram *PlanDiagram
	// group is the group of the plan, to draw its diagram.
	group *state.Group
}

// PlanActionView is a reassignment in a plan, with the current health of the servers involved.
type PlanActionView struct {
	state.Action
	FromLevel Level
	ToLevel   Level
}

// buildPlans returns the pending plans of the groups first, then the plans they executed, newest first.
func buildPlans(groups []state.Group) []PlanView {
	var pending, done []PlanView
	for i := range groups {
		g := &groups[i]
		levels := map[string]Level{}
		for _, s := range g.Servers {
			levels[s.ID] = statusLevel(s.Status)
		}
		actions := func(as []state.Action) []PlanActionView {
			out := make([]PlanActionView, 0, len(as))
			for _, a := range as {
				out = append(out, PlanActionView{Action: a, FromLevel: levels[a.FromServerID], ToLevel: levels[a.ServerID]})
			}
			return out
		}

		if len(g.PendingActions) > 0 {
			p := PlanView{
				Key: "pending-" + g.ID, GroupID: g.ID, GroupName: g.DisplayName,
				Status: "pending", Label: "Pending", Level: LevelWarn, Actions: actions(g.PendingActions), group: g,
			}
			if g.ReadOnly {
				p.Status, p.Label = "read-only", "Not applied, read-only"
			}
			pending = append(pending, p)
		}

		for _, rec := range g.Plans {
			p := PlanView{
				Key: "plan-" + rec.ID, ID: rec.ID, GroupID: g.ID, GroupName: g.DisplayName,
				Status: string(rec.Status), Started: rec.Started, Error: rec.Error, Actions: actions(rec.Actions),
				group: g,
			}
			switch rec.Status {
			case state.PlanExecuting:
				p.Label, p.Level = "Executing", LevelWarn
			case state.PlanFailed:
				p.Label, p.Level = "Failed", LevelError
			default:
				p.Label, p.Level = "Executed", LevelOK
			}
			if rec.Duration > 0 {
				p.Duration = formatLatency(rec.Duration)
			}
			done = append(done, p)
		}
	}

	slices.SortStableFunc(done, func(a, b PlanView) int { return cmp.Compare(b.Started.UnixNano(), a.Started.UnixNano()) })
	// Diagrams are only drawn for the plans that are shown.
	plans := slices.Concat(pending, done)[:min(planLimit, len(pending)+len(done))]
	for i := range plans {
		if len(plans[i].Actions) > 0 {
			plans[i].Diagram = buildPlanDiagram(plans[i].Actions, *plans[i].group)
		}
		plans[i].group = nil // The groups may be sorted after.
	}
	return plans
}
