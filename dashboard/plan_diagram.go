package dashboard

import (
	"cmp"
	"fmt"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// Plan diagram layout, in SVG user units. The SVG is drawn at its natural size, up to the width of the plan card.
const (
	diagramWidth   = 700
	diagramPadding = 8
	diagramBoxW    = 270
	diagramBoxH    = 38
	diagramGap     = 10
	diagramNameMax = 32
	diagramSubMax  = 39 // Fits a full IPv6 address.
)

// PlanDiagram draws a plan within its group: all floating IPs (left) and servers (right). Floating IPs the plan
// moves get a faint line to where they pointed before and a solid one to where the plan moves them, the others a
// thin line to the server they point at.
type PlanDiagram struct {
	Width, Height int
	// Simulated is true for the diagram of a simulation, whose servers can be clicked to change their health.
	Simulated   bool
	FloatingIPs []DiagramBox
	Servers     []DiagramBox
	Edges       []DiagramEdge
}

// DiagramBox is a floating IP or server in a plan diagram.
type DiagramBox struct {
	GraphBox
	// ID is the ID of the server or floating IP.
	ID    string
	Label string
	Sub   string
	// Full is the untruncated name, for the tooltip.
	Full  string
	Level Level
	// Moved is true for floating IPs the plan moves.
	Moved bool
}

// Kinds of lines in a plan diagram.
const (
	edgeUnchanged = "unchanged" // A floating IP the plan doesn't move, to the server it points at.
	edgeBefore    = "before"    // A moved floating IP, to where it pointed before the plan.
	edgeMoved     = "moved"     // A moved floating IP, to where the plan moves it.
)

// DiagramEdge is a line in a plan diagram.
type DiagramEdge struct {
	Path string
	Kind string
}

// buildPlanDiagram draws the plan's actions in its group g. Floating IPs the plan doesn't move are drawn as they
// point now: the dashboard doesn't keep the state of the group at the time of older plans. Without actions it draws
// the group as it is.
func buildPlanDiagram(actions []PlanActionView, g state.Group) *PlanDiagram {
	d := &PlanDiagram{Width: diagramWidth}

	serverIndex := map[string]int{}
	addServer := func(id, name string, level Level) {
		if _, ok := serverIndex[id]; ok || id == "" {
			return
		}
		serverIndex[id] = len(d.Servers)
		level = cmp.Or(level, LevelUnknown)
		d.Servers = append(d.Servers, DiagramBox{
			ID: id, Label: truncate(name, diagramNameMax), Full: name, Sub: levelLabel(level), Level: level,
		})
	}
	for _, s := range g.Servers {
		addServer(s.ID, s.Name, statusLevel(s.Status))
	}
	// Servers the plan used that are no longer in the group.
	for _, a := range actions {
		addServer(a.FromServerID, a.FromServerName, a.FromLevel)
		addServer(a.ServerID, a.ServerName, a.ToLevel)
	}

	moves := map[string]PlanActionView{}
	for _, a := range actions {
		moves[a.FloatingIPID] = a
	}
	type fip struct {
		target string // For floating IPs the plan doesn't move.
		move   *PlanActionView
	}
	var fips []fip
	addFIP := func(id, name, ip, target string) {
		f := fip{target: target}
		if a, ok := moves[id]; ok {
			f.move = &a
			delete(moves, id)
		}
		fips = append(fips, f)
		d.FloatingIPs = append(d.FloatingIPs, DiagramBox{
			ID:    id,
			Label: truncate(name, diagramNameMax), Full: name + " · " + ip, Sub: truncate(ip, diagramSubMax),
			Level: LevelUnknown, Moved: f.move != nil,
		})
	}
	for _, f := range g.FloatingIPs {
		addFIP(f.ID, f.Name, f.IP, f.TargetID)
	}
	// Floating IPs the plan moved that are no longer in the group.
	for _, a := range actions {
		if _, ok := moves[a.FloatingIPID]; ok {
			addFIP(a.FloatingIPID, a.FloatingIPName, a.IP, "")
		}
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

	// Lines into a server are spread over its left side, in the order of the floating IPs.
	type edge struct {
		from GraphBox
		to   int
		kind string
	}
	var edges []edge
	for i, f := range fips {
		from := d.FloatingIPs[i].GraphBox
		if f.move == nil {
			if j, ok := serverIndex[f.target]; ok {
				edges = append(edges, edge{from: from, to: j, kind: edgeUnchanged})
			}
			continue
		}
		if j, ok := serverIndex[f.move.FromServerID]; ok {
			edges = append(edges, edge{from: from, to: j, kind: edgeBefore})
		}
		if j, ok := serverIndex[f.move.ServerID]; ok {
			edges = append(edges, edge{from: from, to: j, kind: edgeMoved})
		}
	}
	incoming := make([]int, len(d.Servers))
	for _, e := range edges {
		incoming[e.to]++
	}
	seen := make([]int, len(d.Servers))
	byKind := map[string][]DiagramEdge{}
	for _, e := range edges {
		to := d.Servers[e.to].GraphBox
		seen[e.to]++
		x1, y1 := e.from.X+e.from.W, e.from.midY()
		x2, y2 := to.X, to.Y+seen[e.to]*to.H/(incoming[e.to]+1)
		dx := (x2 - x1) / 2
		byKind[e.kind] = append(byKind[e.kind], DiagramEdge{
			Path: fmt.Sprintf("M%d %d C%d %d %d %d %d %d", x1, y1, x1+dx, y1, x2-dx, y2, x2, y2),
			Kind: e.kind,
		})
	}
	// The lines the plan draws go on top.
	for _, kind := range []string{edgeUnchanged, edgeBefore, edgeMoved} {
		d.Edges = append(d.Edges, byKind[kind]...)
	}
	return d
}

// levelLabel describes a server's style level, as it is now.
func levelLabel(level Level) string {
	switch level {
	case LevelOK:
		return "healthy now"
	case LevelError:
		return "unhealthy now"
	default:
		return "status unknown"
	}
}
