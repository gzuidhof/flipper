package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
	"github.com/gzuidhof/flipper/resource"
)

// Badge is a short status label, styled by its level.
type Badge struct {
	Level Level
	Text  string
}

// PageData is everything the dashboard page shows.
type PageData struct {
	Overall Badge
	Stats   Stats
	Groups  []GroupView
	Events  []state.Event
	// Plans are the pending and recent plans of all groups, for the activity log.
	Plans []PlanView
}

// Stats are totals over all groups.
type Stats struct {
	Groups      int
	Servers     int
	Healthy     int
	Unhealthy   int
	Unknown     int
	FloatingIPs int
	Pending     int
}

// GroupView is a group prepared for display.
type GroupView struct {
	state.Group
	Status     Badge
	Servers    []ServerView
	Unassigned []FloatingIPView
	// Outside are floating IPs that point at servers that are not part of the group.
	Outside []FloatingIPView
	// Graph is the group drawn as a graph, only set for the page. CompactGraph is the same with a line per node.
	Graph        Graph
	CompactGraph Graph
	// Availability is the share of check results that passed in the last 24 hours, nil without history.
	Availability *Availability
	// ExpiringCerts are the checks whose certificate expires within 14 days, or expired.
	ExpiringCerts []ExpiringCert
	// window is the period of time the group's charts show.
	window chartWindow
	// view is the only view to render, empty for all of them. See PageData.ForView.
	view string
}

// The views of the dashboard. A live update is rendered for the view the page shows, leaving out the others.
const (
	ViewGraph   = "graph"
	ViewCompact = "compact"
	ViewList    = "list"
)

// viewOf returns the view a page asked for, empty (all views) if it isn't one.
func viewOf(view string) string {
	switch view {
	case ViewGraph, ViewCompact, ViewList:
		return view
	}
	return ""
}

// Shows reports whether the view is rendered.
func (gv GroupView) Shows(view string) bool {
	return gv.view == "" || gv.view == view
}

// ForView returns the page with only the given view rendered, all of them if it is empty.
func (p PageData) ForView(view string) PageData {
	p.Groups = slices.Clone(p.Groups)
	for i := range p.Groups {
		p.Groups[i].view = view
	}
	return p
}

// ServerView is a server prepared for display, with the floating IPs that point at it.
type ServerView struct {
	state.Server
	// Level is the style level of the server's status.
	Level       Level
	GroupID     string
	FloatingIPs []FloatingIPView
	Checks      []CheckView
	// Mini is the small latency chart in the list view, nil if there are no results yet.
	Mini *Chart
	// Availability is the share of check results that passed in the last 24 hours, nil without history.
	Availability *Availability
	// Incidents summarizes the periods the server was unhealthy in the last 7 days, nil without any.
	Incidents *IncidentSummary
}

// FloatingIPView is a floating IP prepared for display.
type FloatingIPView struct {
	state.FloatingIP
	// MovingTo and MovingToID are the server the floating IP is about to be reassigned to, if any. Server names
	// need not be unique: lines are drawn by ID.
	MovingTo   string
	MovingToID string
	// DefaultTarget is the name of the floating IP's default target while it points at another server, else empty.
	DefaultTarget string
}

// CheckView is a health check prepared for display.
type CheckView struct {
	state.Check
	Latency string
	// Key identifies the check in live check events.
	Key string
	// TipName names the check and its server in tooltips.
	TipName string
	// Level is the style level of the check's state.
	Level Level
	// Color tells the checks of a server apart in charts.
	Color   string
	Streak  Streak
	Samples []SampleView
	// Buckets are the check's history in the window of the charts.
	Buckets []state.Bucket
	// Results are the recent results for the tooltips of the history bars and bubbles.
	Results ResultsData
	// Cert is the certificate of the check's last TLS connection, nil if it doesn't use TLS.
	Cert *Cert
	// Availability is the share of results that passed in the last 24 hours, nil without history.
	Availability *Availability
}

// Streak is a check's current run of passes or failures, and how close it is to changing state.
type Streak struct {
	// Text is short, e.g. "✓ 12" or "✕ 1/3". Caption says what it counts, e.g. "failures before unhealthy".
	Text    string
	Caption string
	Title   string
	// Level is "ok" while passing, "warn" while about to change state and "error" while failing.
	Level Level
}

// SampleView is a past check result prepared for display.
type SampleView struct {
	state.Sample
	// Streak describes the run this result is part of, e.g. "Failure 2 of 3 before turning unhealthy".
	Streak string
}

// checkColors tell the checks of a server apart.
var checkColors = []string{"#2563eb", "#7c3aed", "#0d9488", "#db2777", "#ca8a04"} //nolint:gochecknoglobals // Constant.

func buildCheckView(groupID string, s state.Server, i int, c state.Check, hist historyFunc, w chartWindow) CheckView {
	cv := CheckView{
		Check:   c,
		Latency: formatLatency(c.LastDuration),
		Key:     checkKey(groupID, s.ID, c.ID),
		TipName: checkLabel(c) + " · " + s.Name,
		Color:   checkColors[i%len(checkColors)],
		Level:   statusLevel(c.State),
		Streak:  streakFor(c),
		Samples: make([]SampleView, 0, len(c.History)),
	}
	for _, sample := range c.History {
		cv.Samples = append(cv.Samples, SampleView{Sample: sample, Streak: sampleStreak(c, sample)})
	}
	cv.Results = buildResultsData(c)
	key := state.CheckKey{GroupID: groupID, ServerID: s.ID, CheckID: c.ID}
	if hist != nil {
		cv.Buckets = hist(key, w.Since, w.Size)
	}
	cv.Cert = certFor(c, w.Until)
	cv.Availability = availabilityFor(hist, key, w.Until, availabilitySpan)
	return cv
}

func streakFor(c state.Check) Streak {
	if len(c.History) == 0 {
		return Streak{}
	}
	if c.History[len(c.History)-1].OK {
		if c.State != string(resource.StatusHealthy) && c.RiseThreshold > 1 {
			return Streak{Text: fmt.Sprintf("✓ %d/%d", c.Rise, c.RiseThreshold), Level: LevelWarn,
				Caption: "passes before healthy",
				Title:   fmt.Sprintf("%d of the %d passes in a row needed to turn healthy", c.Rise, c.RiseThreshold)}
		}
		return Streak{Text: fmt.Sprintf("✓ %d", c.Rise), Level: LevelOK, Caption: "passes in a row",
			Title: fmt.Sprintf("Passed %d times in a row", c.Rise)}
	}
	if c.State != string(resource.StatusUnhealthy) && c.FallThreshold > 1 {
		return Streak{Text: fmt.Sprintf("✕ %d/%d", c.Fall, c.FallThreshold), Level: LevelWarn,
			Caption: "failures before unhealthy",
			Title:   fmt.Sprintf("%d of the %d failures in a row needed to turn unhealthy", c.Fall, c.FallThreshold)}
	}
	return Streak{Text: fmt.Sprintf("✕ %d", c.Fall), Level: LevelError, Caption: "failures in a row",
		Title: fmt.Sprintf("Failed %d times in a row", c.Fall)}
}

func sampleStreak(c state.Check, s state.Sample) string {
	if s.OK {
		if s.State != string(resource.StatusHealthy) && c.RiseThreshold > 1 {
			return fmt.Sprintf("Pass %d of %d needed to turn healthy", s.Rise, c.RiseThreshold)
		}
		return fmt.Sprintf("Pass %d in a row", s.Rise)
	}
	if s.State != string(resource.StatusUnhealthy) && c.FallThreshold > 1 {
		return fmt.Sprintf("Failure %d of %d before turning unhealthy", s.Fall, c.FallThreshold)
	}
	return fmt.Sprintf("Failure %d in a row", s.Fall)
}

// Latency returns the duration of the sample, formatted for display.
func (s SampleView) Latency() string {
	return formatLatency(s.Duration)
}

func buildPage(groups []state.Group, events []state.Event, hist historyFunc, now time.Time) PageData {
	page := PageData{
		Overall: Badge{Level: LevelOK, Text: "All systems healthy"},
		Events:  events,
		Plans:   buildPlans(groups),
	}

	slices.SortStableFunc(groups, func(a, b state.Group) int {
		return cmp.Or(cmp.Compare(a.DisplayName, b.DisplayName), cmp.Compare(a.ID, b.ID))
	})
	for _, g := range groups {
		gv := buildGroupView(g, hist, newChartWindow(now, smallChartSpan, smallChartSize))
		gv.Graph = buildGraph(gv)
		gv.CompactGraph = buildCompactGraph(gv)
		page.Groups = append(page.Groups, gv)

		page.Stats.Groups++
		page.Stats.FloatingIPs += len(g.FloatingIPs)
		page.Stats.Pending += len(g.PendingActions)
		for _, s := range g.Servers {
			page.Stats.Servers++
			switch resource.Status(s.Status) {
			case resource.StatusHealthy:
				page.Stats.Healthy++
			case resource.StatusUnhealthy:
				page.Stats.Unhealthy++
			default:
				page.Stats.Unknown++
			}
		}

		if gv.Status.Level.rank() > page.Overall.Level.rank() {
			page.Overall.Level = gv.Status.Level
		}
	}

	switch {
	case len(groups) == 0:
		page.Overall = Badge{Level: LevelUnknown, Text: "Waiting for monitors to start"}
	case page.Stats.Unhealthy > 0:
		page.Overall.Text = fmt.Sprintf("%d of %d servers unhealthy", page.Stats.Unhealthy, page.Stats.Servers)
	case page.Overall.Level == LevelWarn:
		page.Overall.Text = "Needs attention"
	case page.Overall.Level == LevelUnknown:
		page.Overall.Text = "Checking health"
	}
	return page
}

// buildGroupView prepares a group for display, with the check history in the window w for its charts.
func buildGroupView(g state.Group, hist historyFunc, w chartWindow) GroupView {
	gv := GroupView{Group: g, Status: groupStatus(g), window: w}

	movingTo := map[string]string{}
	movingToID := map[string]string{}
	for _, a := range g.PendingActions {
		movingTo[a.FloatingIPID] = a.ServerName
		movingToID[a.FloatingIPID] = a.ServerID
	}

	byServer := map[string][]FloatingIPView{}
	known := map[string]bool{}
	for _, s := range g.Servers {
		known[s.ID] = true
	}
	for _, f := range g.FloatingIPs {
		fv := FloatingIPView{FloatingIP: f, MovingTo: movingTo[f.ID], MovingToID: movingToID[f.ID]}
		if f.DefaultTargetID != "" && f.DefaultTargetID != f.TargetID {
			fv.DefaultTarget = g.ServerName(f.DefaultTargetID)
		}
		switch {
		case f.TargetID == "":
			gv.Unassigned = append(gv.Unassigned, fv)
		case !known[f.TargetID]:
			gv.Outside = append(gv.Outside, fv)
		default:
			byServer[f.TargetID] = append(byServer[f.TargetID], fv)
		}
	}

	for _, s := range g.Servers {
		sv := ServerView{Server: s, Level: statusLevel(s.Status), GroupID: g.ID, FloatingIPs: byServer[s.ID]}
		for i, c := range s.Checks {
			sv.Checks = append(sv.Checks, buildCheckView(g.ID, s, i, c, hist, w))
		}
		sv.Mini = buildChart(sv.Checks, miniChartArea, w)
		server := &Availability{}
		for _, c := range sv.Checks {
			server.add(c.Availability)
			if c.Cert != nil && c.Cert.Level != LevelOK {
				gv.ExpiringCerts = append(gv.ExpiringCerts, ExpiringCert{Check: checkLabel(c.Check), Server: s.Name, Cert: *c.Cert})
			}
		}
		sv.Availability = server.finish()
		_, sv.Incidents = incidentsFor(s, w.Until, incidentSpan)
		gv.Servers = append(gv.Servers, sv)
	}

	group := &Availability{}
	for _, sv := range gv.Servers {
		group.add(sv.Availability)
	}
	gv.Availability = group.finish()
	if len(gv.ExpiringCerts) > 0 && (gv.Status.Level == LevelOK || gv.Status.Level == LevelUnknown) {
		gv.Status = Badge{Level: LevelWarn, Text: "Certificate expiring"}
	}
	return gv
}

// ExpiringCert is a check whose certificate expires soon, or expired.
type ExpiringCert struct {
	Check  string
	Server string
	Cert   Cert
}

func groupStatus(g state.Group) Badge {
	unhealthy, unknown := 0, 0
	for _, s := range g.Servers {
		switch resource.Status(s.Status) {
		case resource.StatusHealthy:
		case resource.StatusUnhealthy:
			unhealthy++
		default:
			unknown++
		}
	}

	switch {
	case unhealthy > 0:
		// While most servers are healthy the group still serves (from fewer servers): a warning, not an error.
		level := LevelError
		if unhealthy*2 < len(g.Servers) {
			level = LevelWarn
		}
		return Badge{Level: level, Text: fmt.Sprintf("%d unhealthy", unhealthy)}
	case !g.HasResources:
		return Badge{Level: LevelUnknown, Text: "Starting"}
	case g.PollError != "":
		return Badge{Level: LevelWarn, Text: "Polling failing"}
	case g.NotifyError != "":
		return Badge{Level: LevelWarn, Text: "Notifications failing"}
	case len(g.PendingActions) > 0 && g.ReadOnly:
		return Badge{Level: LevelWarn, Text: "Out of place"}
	case len(g.PendingActions) > 0:
		return Badge{Level: LevelWarn, Text: "Reassigning"}
	case unknown > 0:
		return Badge{Level: LevelUnknown, Text: "Checking"}
	case len(g.Servers) == 0:
		return Badge{Level: LevelWarn, Text: "No servers"}
	default:
		return Badge{Level: LevelOK, Text: "Healthy"}
	}
}
