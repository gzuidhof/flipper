package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// incidentSpan is the period over which incidents are summarized, and the uptime strip is drawn.
const incidentSpan = state.IncidentRetention

// IncidentView is a period a server was unhealthy, prepared for display.
type IncidentView struct {
	state.Incident
	Ongoing bool
	// Duration is how long it lasted, or has lasted so far, e.g. "14m".
	Duration string
}

// IncidentSummary is a server's incidents over the last incidentSpan, nil without any.
type IncidentSummary struct {
	Count int
	// Down is the time the server was unhealthy within the span, e.g. "14m".
	Down    string
	Ongoing bool
}

// Text describes the summary, e.g. "2 incidents in the last 7 days · 14m unhealthy".
func (s IncidentSummary) Text() string {
	return plural(s.Count, "incident") + " in the last " + plural(int(incidentSpan/(24*time.Hour)), "day") + " · " +
		s.Down + " unhealthy"
}

// incidentsFor returns the server's incidents that overlap the last span, newest first, and their summary (nil
// without any).
func incidentsFor(s state.Server, now time.Time, span time.Duration) ([]IncidentView, *IncidentSummary) {
	since := now.Add(-span)
	var views []IncidentView
	var down time.Duration
	summary := &IncidentSummary{}
	for _, inc := range slices.Backward(s.Incidents) {
		end := inc.End
		if end.IsZero() {
			end = now
		}
		if !end.After(since) {
			continue
		}
		summary.Count++
		summary.Ongoing = summary.Ongoing || inc.End.IsZero()
		// Only the part within the span counts as down time.
		start := inc.Start
		if start.Before(since) {
			start = since
		}
		down += end.Sub(start)
		views = append(views, IncidentView{Incident: inc, Ongoing: inc.End.IsZero(),
			Duration: formatSpan(roundSpan(end.Sub(inc.Start)))})
	}
	if summary.Count == 0 {
		return nil, nil
	}
	summary.Down = formatSpan(roundSpan(down))
	return views, summary
}

// UptimeStrip is the share of a server's check results that passed, per hour, over the last incidentSpan.
type UptimeStrip struct {
	Cells []UptimeCell
}

// UptimeCell is an hour of an uptime strip.
type UptimeCell struct {
	Start, End time.Time
	Passed     int
	Count      int
	// Level is "ok" if all results passed, "warn" if most did, "error" if fewer than 95% did, and "unknown" without
	// results.
	Level Level
	// Title describes the hour's results for its tooltip, e.g. "1,170 of 1,200 checks passed".
	Title string
}

// uptimeStrip returns the server's uptime per hour over the last incidentSpan, the current hour last.
func uptimeStrip(groupID string, s state.Server, hist historyFunc, now time.Time) UptimeStrip {
	hours := int(incidentSpan / time.Hour)
	first := now.Truncate(time.Hour).Add(-time.Duration(hours-1) * time.Hour)
	strip := UptimeStrip{Cells: make([]UptimeCell, hours)}
	for i := range strip.Cells {
		start := first.Add(time.Duration(i) * time.Hour)
		strip.Cells[i] = UptimeCell{Start: start, End: start.Add(time.Hour)}
	}
	if hist != nil {
		for _, c := range s.Checks {
			key := state.CheckKey{GroupID: groupID, ServerID: s.ID, CheckID: c.ID}
			for _, b := range hist(key, first, time.Hour) {
				i := int(b.Start.Sub(first) / time.Hour)
				if i < 0 || i >= hours {
					continue
				}
				strip.Cells[i].Passed += b.Passed()
				strip.Cells[i].Count += b.Count
			}
		}
	}
	for i := range strip.Cells {
		cell := &strip.Cells[i]
		switch {
		case cell.Count == 0:
			cell.Level, cell.Title = LevelUnknown, "No results"
		case cell.Passed == cell.Count:
			cell.Level = LevelOK
		case float64(cell.Passed)/float64(cell.Count) >= 0.95:
			cell.Level = LevelWarn
		default:
			cell.Level = LevelError
		}
		if cell.Count > 0 {
			cell.Title = fmt.Sprintf("%s of %s checks passed", thousands(cell.Passed), thousands(cell.Count))
		}
	}
	return strip
}

// thousands formats a number with thousands separators, e.g. "1,200".
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
