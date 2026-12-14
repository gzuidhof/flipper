package dashboard

import (
	"cmp"
	"slices"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// ServerDetail is everything the detail panel of a server shows.
type ServerDetail struct {
	// Range is the name of the period the chart shows, Ranges are the names of all of them.
	Range  string
	Ranges []string
	// RangePer describes the size of the chart's buckets, e.g. "per minute".
	RangePer string
	// Incidents are the periods the server was unhealthy in the last 7 days, newest first. Uptime is the share of
	// its check results that passed per hour over that time.
	Incidents []IncidentView
	Uptime    UptimeStrip
	// Week is the share of the server's check results that passed in the last 7 days, nil without history.
	Week      *Availability
	GroupID   string
	GroupName string
	ReadOnly  bool
	Server    ServerView
	Chart     *Chart
	Checks    []CheckDetail
	// Incoming and Outgoing are pending moves of floating IPs to and away from the server.
	Incoming []state.Action
	Outgoing []state.Action
	// Results are the recent results of all checks, newest first.
	Results []ResultRow
}

// CheckDetail is a check with its configuration.
type CheckDetail struct {
	CheckView
	// Config is nil if the check's configuration is not known.
	Config *state.CheckConfig
}

// ResultRow is a past check result in the detail panel.
type ResultRow struct {
	SampleView
	Check string
	Color string
}

// buildServerDetail returns the details of a server in a group, with its chart over the range, and false if the
// server is not in the group.
func buildServerDetail(
	g state.Group, serverID string, hist historyFunc, rng chartRange, now time.Time,
) (ServerDetail, bool) {
	w := newChartWindow(now, rng.Span, rng.Size)
	gv := buildGroupView(g, hist, w)
	idx := slices.IndexFunc(gv.Servers, func(s ServerView) bool { return s.ID == serverID })
	if idx < 0 {
		return ServerDetail{}, false
	}
	sv := gv.Servers[idx]

	d := ServerDetail{
		Range:     rng.Name,
		RangePer:  rng.Per,
		GroupID:   g.ID,
		GroupName: g.DisplayName,
		ReadOnly:  g.ReadOnly,
		Server:    sv,
		Chart:     buildChart(sv.Checks, largeChartArea, w),
	}
	for _, r := range chartRanges {
		d.Ranges = append(d.Ranges, r.Name)
	}
	week := &Availability{}
	for _, c := range sv.Checks {
		week.add(availabilityFor(hist, state.CheckKey{GroupID: g.ID, ServerID: sv.ID, CheckID: c.ID}, now, weekSpan))
		d.Checks = append(d.Checks, CheckDetail{CheckView: c, Config: g.CheckConfig(c.ConfigID)})
		for _, s := range c.Samples {
			d.Results = append(d.Results, ResultRow{SampleView: s, Check: checkLabel(c.Check), Color: c.Color})
		}
	}
	d.Week = week.finish()
	d.Incidents, _ = incidentsFor(sv.Server, now, incidentSpan)
	d.Uptime = uptimeStrip(g.ID, sv.Server, hist, now)
	slices.SortStableFunc(d.Results, func(a, b ResultRow) int { return cmp.Compare(b.At.UnixNano(), a.At.UnixNano()) })

	for _, a := range g.PendingActions {
		switch {
		case a.ServerID == serverID:
			d.Incoming = append(d.Incoming, a)
		case a.FromServerID == serverID:
			d.Outgoing = append(d.Outgoing, a)
		}
	}
	return d, true
}
