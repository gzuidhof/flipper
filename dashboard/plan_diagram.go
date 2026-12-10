package dashboard

import (
	"cmp"
	"fmt"
)

// Plan diagram layout, in SVG user units. The SVG scales to the width of the plan card.
const (
	diagramWidth   = 560
	diagramPadding = 8
	diagramBoxW    = 200
	diagramBoxH    = 38
	diagramGap     = 10
	diagramNameMax = 24
	diagramSubMax  = 28
)

// PlanDiagram draws a plan: the floating IPs it moves (left), the servers involved (right), a faint line to where
// each floating IP pointed before and a solid one to where the plan moves it.
type PlanDiagram struct {
	Width, Height int
	FloatingIPs   []DiagramBox
	Servers       []DiagramBox
	Edges         []DiagramEdge
}

// DiagramBox is a floating IP or server in a plan diagram.
type DiagramBox struct {
	GraphBox
	Label string
	Sub   string
	// Full is the untruncated name, for the tooltip.
	Full  string
	Level string
}

// DiagramEdge is a line in a plan diagram.
type DiagramEdge struct {
	Path string
	// From is true for the line to where the floating IP pointed before the plan.
	From bool
}

func buildPlanDiagram(actions []PlanActionView) *PlanDiagram {
	if len(actions) == 0 {
		return nil
	}
	d := &PlanDiagram{Width: diagramWidth}

	// The servers involved, in order of appearance: where floating IPs come from and go to.
	serverIndex := map[string]int{}
	addServer := func(id, name, level string) {
		if id == "" {
			return
		}
		if _, ok := serverIndex[id]; ok {
			return
		}
		serverIndex[id] = len(d.Servers)
		d.Servers = append(d.Servers, DiagramBox{
			Label: truncate(name, diagramNameMax), Full: name, Sub: levelLabel(level), Level: cmp.Or(level, "unknown"),
		})
	}
	for _, a := range actions {
		addServer(a.FromServerID, a.FromServerName, a.FromLevel)
		addServer(a.ServerID, a.ServerName, a.ToLevel)
	}
	for _, a := range actions {
		d.FloatingIPs = append(d.FloatingIPs, DiagramBox{
			Label: truncate(a.FloatingIPName, diagramNameMax), Full: a.FloatingIPName + " · " + a.IP,
			Sub: truncate(a.IP, diagramSubMax), Level: "unknown",
		})
	}

	// Columns, the shorter one centered against the taller one.
	column := func(boxes []DiagramBox) int {
		return len(boxes)*(diagramBoxH+diagramGap) - diagramGap
	}
	left, right := column(d.FloatingIPs), column(d.Servers)
	height := max(left, right)
	d.Height = height + 2*diagramPadding
	place := func(boxes []DiagramBox, x, colHeight int) {
		y := diagramPadding + (height-colHeight)/2
		for i := range boxes {
			boxes[i].GraphBox = GraphBox{X: x, Y: y, W: diagramBoxW, H: diagramBoxH}
			y += diagramBoxH + diagramGap
		}
	}
	place(d.FloatingIPs, diagramPadding, left)
	place(d.Servers, diagramWidth-diagramPadding-diagramBoxW, right)

	// Lines into a server are spread over its left side.
	type edge struct {
		from GraphBox
		to   int
		old  bool
	}
	var edges []edge
	for i, a := range actions {
		if j, ok := serverIndex[a.FromServerID]; ok {
			edges = append(edges, edge{from: d.FloatingIPs[i].GraphBox, to: j, old: true})
		}
		if j, ok := serverIndex[a.ServerID]; ok {
			edges = append(edges, edge{from: d.FloatingIPs[i].GraphBox, to: j})
		}
	}
	incoming := make([]int, len(d.Servers))
	for _, e := range edges {
		incoming[e.to]++
	}
	seen := make([]int, len(d.Servers))
	for _, e := range edges {
		to := d.Servers[e.to].GraphBox
		seen[e.to]++
		x1, y1 := e.from.X+e.from.W, e.from.midY()
		x2, y2 := to.X, to.Y+seen[e.to]*to.H/(incoming[e.to]+1)
		dx := (x2 - x1) / 2
		d.Edges = append(d.Edges, DiagramEdge{
			Path: fmt.Sprintf("M%d %d C%d %d %d %d %d %d", x1, y1, x1+dx, y1, x2-dx, y2, x2, y2),
			From: e.old,
		})
	}
	// The lines a plan draws go on top of the ones it replaces.
	old := make([]DiagramEdge, 0, len(d.Edges))
	var current []DiagramEdge
	for _, e := range d.Edges {
		if e.From {
			old = append(old, e)
		} else {
			current = append(current, e)
		}
	}
	d.Edges = append(old, current...)
	return d
}

// levelLabel describes a server's style level, as it is now.
func levelLabel(level string) string {
	switch level {
	case "ok":
		return "healthy now"
	case "error":
		return "unhealthy now"
	default:
		return "status unknown"
	}
}
