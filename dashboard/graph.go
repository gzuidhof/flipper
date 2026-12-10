package dashboard

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// Graph layout, in SVG user units. The SVG scales to the width of the page.
const (
	graphWidth   = 820
	graphPadding = 12
	nodeGap      = 14

	fipWidth  = 280
	fipHeight = 46

	serverWidth     = 380
	serverTextLine  = 16
	checkRowHeight  = 19
	serverPadBottom = 10

	// A check row is: status dot, label, streak, color swatch, and its most recent results, newest on the right.
	checkStreakX        = 162
	checkSwatchX        = 214
	historyBubbles      = 20
	historyBubbleRadius = 2.5
	historyBubbleStep   = 7

	// Text is shortened to fit the nodes, the full text is in a tooltip.
	fipNameMax    = 32
	fipSubMax     = 39 // Fits a full IPv6 address.
	serverNameMax = 30
	serverLineMax = 52
	checkLabelMax = 18
)

// Graph is a group drawn as floating IPs (left) pointing at servers (right).
type Graph struct {
	Width, Height int
	FloatingIPs   []GraphFloatingIP
	Servers       []GraphServer
	// Outside is a placeholder node for servers outside the group that floating IPs point at, nil if there are none.
	Outside *GraphBox
	Edges   []GraphEdge
}

// GraphBox is a rectangle in the graph.
type GraphBox struct {
	X, Y, W, H int
}

func (b GraphBox) midY() int { return b.Y + b.H/2 }

// GraphFloatingIP is a floating IP node.
type GraphFloatingIP struct {
	GraphBox
	FloatingIPView
	Label string
	Sub   GraphText
	// Accent is the path of the colored strip on the left of the node.
	Accent string
	// Level is the style level of the floating IP, following the health of the server it points at.
	Level string
}

// GraphServer is a server node, with its checks drawn inside.
type GraphServer struct {
	GraphBox
	Server ServerView
	Label  string
	Level  string
	// Accent is the path of the colored strip on the top of the node.
	Accent string
	// Lines are the lines of text under the name: the location and the IPs.
	Lines  []GraphText
	Checks []GraphCheck
	// Chart is the latency chart of the checks, nil if there are no results yet.
	Chart *Chart
}

// GraphText is a line of text in a node, shortened to fit. Full is the whole text.
type GraphText struct {
	Y    int
	Text string
	Full string
}

// GraphCheck is a check drawn inside a server node, relative to the node.
type GraphCheck struct {
	CheckView
	CX, CY  int
	StreakX int
	SwatchX int
	Label   string
	Title   string
	History []GraphSample
}

// GraphSample is a past check result, drawn as a bubble.
type GraphSample struct {
	SampleView
	// Index is the index of the result in the check's history, for its tooltip.
	Index int
	CX    int
	R     float64
}

// GraphEdge is a line from a floating IP to a server.
type GraphEdge struct {
	Path  string
	Level string
	// Pending is true for a reassignment that is about to happen (or would, for read-only groups).
	Pending bool
	// Default is true for the thin line to a floating IP's default target (where it points when every server is
	// healthy), drawn while it points elsewhere.
	Default bool
}

func buildGraph(gv GroupView) Graph {
	g := Graph{Width: graphWidth}

	serverIndex := map[string]int{}
	for i, s := range gv.Servers {
		serverIndex[s.ID] = i
	}

	// Servers column.
	y := 0
	for _, s := range gv.Servers {
		node := GraphServer{
			Server: s,
			Label:  truncate(s.Name, serverNameMax),
			Level:  s.Level,
		}

		// The name is on the first line, then the location and IPs. IPv6 gets a line of its own, it's long.
		first := s.Location
		if s.IPv4 != "" {
			first += " · " + s.IPv4
		}
		lines := []string{first}
		if s.IPv6 != "" {
			lines = append(lines, s.IPv6)
		}
		y0 := 27
		for i, l := range lines {
			node.Lines = append(node.Lines, GraphText{Y: y0 + (i+1)*serverTextLine, Text: truncate(l, serverLineMax), Full: l})
		}
		headHeight := y0 + len(lines)*serverTextLine + 9

		for j, c := range s.Checks {
			title := fmt.Sprintf("%s: %s", checkLabel(c.Check), c.State)
			if c.LastError != "" {
				title += " · " + c.LastError
			} else if l := formatLatency(c.LastDuration); l != "" {
				title += " · " + l
			}
			node.Checks = append(node.Checks, GraphCheck{
				CheckView: c,
				CX:        20,
				CY:        headHeight + j*checkRowHeight + 4,
				StreakX:   checkStreakX,
				SwatchX:   checkSwatchX,
				Label:     shortCheckLabel(c.Check),
				Title:     title,
				History:   historyBubblesFor(c.Samples),
			})
		}
		height := headHeight + len(s.Checks)*checkRowHeight
		if chart := buildNodeChart(s.Checks, height+6, gv.window); chart != nil {
			node.Chart = chart
			height = chart.Y + chart.H + 6
		}
		height += serverPadBottom
		node.GraphBox = GraphBox{X: graphWidth - graphPadding - serverWidth, Y: y, W: serverWidth, H: height}
		node.Accent = accentTop(serverWidth)
		g.Servers = append(g.Servers, node)
		y += height + nodeGap
	}
	if len(gv.Outside) > 0 {
		g.Outside = &GraphBox{X: graphWidth - graphPadding - serverWidth, Y: y, W: serverWidth, H: fipHeight}
		y += fipHeight + nodeGap
	}
	rightHeight := max(0, y-nodeGap)

	// Floating IPs column, ordered by the server they point at to keep lines from crossing.
	type sortedFIP struct {
		FloatingIPView
		rank int
	}
	var fips []sortedFIP
	for _, s := range gv.Servers {
		for _, f := range s.FloatingIPs {
			fips = append(fips, sortedFIP{f, serverIndex[s.ID]})
		}
	}
	for _, f := range gv.Outside {
		fips = append(fips, sortedFIP{f, len(gv.Servers)})
	}
	for _, f := range gv.Unassigned {
		fips = append(fips, sortedFIP{f, len(gv.Servers) + 1})
	}
	slices.SortStableFunc(fips, func(a, b sortedFIP) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.Name, b.Name))
	})

	y = 0
	for _, f := range fips {
		level := "unknown"
		if i, ok := serverIndex[f.TargetID]; ok {
			level = g.Servers[i].Level
		}
		g.FloatingIPs = append(g.FloatingIPs, GraphFloatingIP{
			GraphBox:       GraphBox{X: graphPadding, Y: y, W: fipWidth, H: fipHeight},
			FloatingIPView: f.FloatingIPView,
			Label:          truncate(f.Name, fipNameMax),
			Sub:            fipSub(f.FloatingIPView),
			Accent:         accentLeft(fipHeight),
			Level:          level,
		})
		y += fipHeight + nodeGap
	}
	leftHeight := max(0, y-nodeGap)

	// Center the shorter column against the taller one.
	height := max(leftHeight, rightHeight)
	g.Height = height + 2*graphPadding
	shiftLeft, shiftRight := graphPadding+(height-leftHeight)/2, graphPadding+(height-rightHeight)/2
	for i := range g.FloatingIPs {
		g.FloatingIPs[i].Y += shiftLeft
	}
	for i := range g.Servers {
		g.Servers[i].Y += shiftRight
	}
	if g.Outside != nil {
		g.Outside.Y += shiftRight
	}

	g.Edges = buildEdges(g, serverIndex)
	return g
}

// buildEdges draws a line from every floating IP to the server it points at, a dashed one to the server it is
// about to be moved to, and a thin one to its default target if it points elsewhere. Lines into a server are spread
// over its left side, in the order of their sources.
func buildEdges(g Graph, serverIndex map[string]int) []GraphEdge {
	type edge struct {
		from      GraphBox
		to        *GraphBox
		level     string
		pending   bool
		isDefault bool
	}
	var edges []edge
	for _, f := range g.FloatingIPs {
		if i, ok := serverIndex[f.TargetID]; ok {
			edges = append(edges, edge{from: f.GraphBox, to: &g.Servers[i].GraphBox, level: g.Servers[i].Level})
		} else if f.TargetID != "" && g.Outside != nil {
			edges = append(edges, edge{from: f.GraphBox, to: g.Outside, level: "unknown"})
		}
		if i, ok := serverIndex[f.DefaultTargetID]; ok && f.DefaultTargetID != f.TargetID &&
			f.MovingTo != g.Servers[i].Server.Name {
			edges = append(edges, edge{from: f.GraphBox, to: &g.Servers[i].GraphBox, level: "unknown", isDefault: true})
		}
		if f.MovingTo == "" {
			continue
		}
		for i := range g.Servers {
			if g.Servers[i].Server.Name == f.MovingTo {
				edges = append(edges, edge{from: f.GraphBox, to: &g.Servers[i].GraphBox, level: "warn", pending: true})
				break
			}
		}
	}

	incoming := map[*GraphBox][]int{}
	for i, e := range edges {
		incoming[e.to] = append(incoming[e.to], i)
	}

	out := make([]GraphEdge, len(edges))
	for to, idx := range incoming {
		for n, i := range idx {
			e := edges[i]
			x1, y1 := e.from.X+e.from.W, e.from.midY()
			x2, y2 := to.X, to.Y+(n+1)*to.H/(len(idx)+1)
			dx := (x2 - x1) / 2
			out[i] = GraphEdge{
				Path:    fmt.Sprintf("M%d %d C%d %d %d %d %d %d", x1, y1, x1+dx, y1, x2-dx, y2, x2, y2),
				Level:   e.level,
				Pending: e.pending,
				Default: e.isDefault,
			}
		}
	}
	// Default target lines at the bottom, pending lines on top.
	layer := func(e GraphEdge) int {
		switch {
		case e.Default:
			return 0
		case e.Pending:
			return 2
		default:
			return 1
		}
	}
	slices.SortStableFunc(out, func(a, b GraphEdge) int { return cmp.Compare(layer(a), layer(b)) })
	return out
}

func fipSub(f FloatingIPView) GraphText {
	text := f.IP
	if f.TargetID == "" {
		text += " · unassigned"
	}
	return GraphText{Text: truncate(text, fipSubMax), Full: text}
}

// historyBubblesFor lays out the most recent samples right-aligned in a check row.
func historyBubblesFor(history []SampleView) []GraphSample {
	first := max(0, len(history)-historyBubbles)
	history = history[first:]
	bubbles := make([]GraphSample, 0, len(history))
	last := serverWidth - 14
	for i, s := range history {
		bubbles = append(bubbles, GraphSample{
			SampleView: s,
			Index:      first + i,
			CX:         last - (len(history)-1-i)*historyBubbleStep,
			R:          historyBubbleRadius,
		})
	}
	return bubbles
}

// Nodes are rounded rectangles; their accent strips are drawn as the part of that shape within accentSize of an
// edge, so the strip follows the rounded corners.
const (
	nodeRadius = 6
	accentSize = 4
)

// accentInset is how far the rounded corner is from the edge at accentSize into the node.
func accentInset() float64 {
	return nodeRadius - math.Sqrt(nodeRadius*nodeRadius-(nodeRadius-accentSize)*(nodeRadius-accentSize))
}

func accentLeft(h int) string {
	i := accentInset()
	return fmt.Sprintf("M%d %.2f A%d %d 0 0 0 0 %d V%d A%d %d 0 0 0 %d %.2f Z",
		accentSize, i, nodeRadius, nodeRadius, nodeRadius, h-nodeRadius, nodeRadius, nodeRadius, accentSize, float64(h)-i)
}

func accentTop(w int) string {
	i := accentInset()
	return fmt.Sprintf("M%.2f %d A%d %d 0 0 1 %d 0 H%d A%d %d 0 0 1 %.2f %d Z",
		i, accentSize, nodeRadius, nodeRadius, nodeRadius, w-nodeRadius, nodeRadius, nodeRadius, float64(w)-i, accentSize)
}

// shortCheckLabel is the label of a check, shortened to fit a graph node. The IP version is always kept.
func shortCheckLabel(c state.Check) string {
	if c.IPVersion == "" {
		return truncate(c.DisplayName, checkLabelMax)
	}
	v := shortIPVersion(c.IPVersion)
	return truncate(c.DisplayName, checkLabelMax-len(v)-1) + " " + v
}

// checkLabel is the name of a check, with its IP version.
func checkLabel(c state.Check) string {
	if c.IPVersion == "" {
		return c.DisplayName
	}
	return c.DisplayName + " " + shortIPVersion(c.IPVersion)
}

func statusLevel(status string) string {
	switch status {
	case "healthy":
		return "ok"
	case "unhealthy":
		return "error"
	default:
		return "unknown"
	}
}

func shortIPVersion(v string) string {
	switch v {
	case "ipv4":
		return "v4"
	case "ipv6":
		return "v6"
	default:
		return v
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
