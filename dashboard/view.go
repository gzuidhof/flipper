package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/gzuidhof/flipper/resource"
)

// Badge is a short status label. Level is one of "ok", "warn", "error" or "unknown", and is used for styling.
type Badge struct {
	Level string
	Text  string
}

func (b Badge) rank() int {
	switch b.Level {
	case "error":
		return 3
	case "warn":
		return 2
	case "unknown":
		return 1
	default:
		return 0
	}
}

// PageData is everything the dashboard page shows.
type PageData struct {
	Version string
	Overall Badge
	Stats   Stats
	Groups  []GroupView
	Events  []Event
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
	Group
	Status     Badge
	Servers    []ServerView
	Unassigned []FloatingIPView
	// Outside are floating IPs that point at servers that are not part of the group.
	Outside []FloatingIPView
	Graph   Graph
}

// ServerView is a server prepared for display, with the floating IPs that point at it.
type ServerView struct {
	Server
	FloatingIPs []FloatingIPView
	Checks      []CheckView
}

// FloatingIPView is a floating IP prepared for display.
type FloatingIPView struct {
	FloatingIP
	// MovingTo is the name of the server the floating IP is about to be reassigned to, if any.
	MovingTo string
}

// CheckView is a health check prepared for display.
type CheckView struct {
	Check
	Latency string
	// Key identifies the check in live check events.
	Key string
	// TipName names the check and its server in tooltips.
	TipName string
}

// Latency returns the duration of the sample, formatted for display.
func (s Sample) Latency() string {
	return formatLatency(s.Duration)
}

func buildPage(version string, groups []Group, events []Event) PageData {
	page := PageData{
		Version: version,
		Overall: Badge{Level: "ok", Text: "All systems healthy"},
		Events:  events,
	}

	slices.SortStableFunc(groups, func(a, b Group) int {
		return cmp.Or(cmp.Compare(a.DisplayName, b.DisplayName), cmp.Compare(a.ID, b.ID))
	})
	for _, g := range groups {
		gv := buildGroupView(g)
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

		if gv.Status.rank() > page.Overall.rank() {
			page.Overall.Level = gv.Status.Level
		}
	}

	switch {
	case len(groups) == 0:
		page.Overall = Badge{Level: "unknown", Text: "Waiting for monitors to start"}
	case page.Stats.Unhealthy > 0:
		page.Overall.Text = fmt.Sprintf("%d of %d servers unhealthy", page.Stats.Unhealthy, page.Stats.Servers)
	case page.Overall.Level == "warn":
		page.Overall.Text = "Needs attention"
	case page.Overall.Level == "unknown":
		page.Overall.Text = "Checking health"
	}
	return page
}

func buildGroupView(g Group) GroupView {
	gv := GroupView{Group: g, Status: groupStatus(g)}

	movingTo := map[string]string{}
	for _, a := range g.PendingActions {
		movingTo[a.FloatingIPID] = a.ServerName
	}

	byServer := map[string][]FloatingIPView{}
	known := map[string]bool{}
	for _, s := range g.Servers {
		known[s.ID] = true
	}
	for _, f := range g.FloatingIPs {
		fv := FloatingIPView{FloatingIP: f, MovingTo: movingTo[f.ID]}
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
		sv := ServerView{Server: s, FloatingIPs: byServer[s.ID]}
		for _, c := range s.Checks {
			sv.Checks = append(sv.Checks, CheckView{
				Check: c, Latency: formatLatency(c.LastDuration), Key: checkKey(g.ID, s.ID, c.ID),
				TipName: checkLabel(c) + " · " + s.Name,
			})
		}
		gv.Servers = append(gv.Servers, sv)
	}
	gv.Graph = buildGraph(gv)
	return gv
}

func groupStatus(g Group) Badge {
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
		return Badge{Level: "error", Text: fmt.Sprintf("%d unhealthy", unhealthy)}
	case !g.HasResources:
		return Badge{Level: "unknown", Text: "Starting"}
	case g.PollError != "":
		return Badge{Level: "warn", Text: "Polling failing"}
	case len(g.PendingActions) > 0 && g.ReadOnly:
		return Badge{Level: "warn", Text: "Out of place"}
	case len(g.PendingActions) > 0:
		return Badge{Level: "warn", Text: "Reassigning"}
	case unknown > 0:
		return Badge{Level: "unknown", Text: "Checking"}
	case len(g.Servers) == 0:
		return Badge{Level: "warn", Text: "No servers"}
	default:
		return Badge{Level: "ok", Text: "Healthy"}
	}
}

func formatLatency(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < 10*time.Millisecond:
		return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	default:
		return fmt.Sprintf("%.2f s", d.Seconds())
	}
}
