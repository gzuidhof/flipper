package dashboard

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// Graph layout, in SVG user units. The SVG scales to the width of the page.
const (
	graphWidth   = 960
	graphPadding = 12
	nodeGap      = 14

	fipWidth  = 340
	fipHeight = 46

	serverWidth     = 480
	serverTextLine  = 16
	checkRowHeight  = 19
	serverPadBottom = 10

	// A check row is: status dot, label, streak, color swatch, and its most recent results, newest on the right.
	checkStreakX        = 190
	checkSwatchX        = 242
	historyBubbles      = 20
	historyBubbleRadius = 2.5
	historyBubbleStep   = 7

	// Text is shortened to fit the nodes, the full text is in a tooltip.
	fipNameMax    = 40
	fipSubMax     = 42 // Fits a full IPv6 address.
	serverNameMax = 46
	serverLineMax = 64
	checkLabelMax = 22
)

// The compact graph is the graph at a smaller scale: a floating IP on one line, and a server with a row per check,
// where the IPv4 and IPv6 runs of a check share the row. The latency chart is left out, it is in the server's
// details, as are its IPs.
const (
	compactFIPHeight = 24
	compactNodeGap   = 6

	compactServerHead = 26
	compactRowHeight  = 14
	compactServerPad  = 5

	// The runs of the checks in a row are side by side, between compactRunsX and the right edge.
	compactRunsX       = 136
	compactRunsEnd     = serverWidth - 10
	compactBubbleStep  = 6
	compactBubbleR     = 2
	compactRunLabelGap = 26 // Room for the dot and the IP version before the bubbles.

	compactFIPLineMax    = 46 // The name and the address share the line: a shorter address leaves more of the name.
	compactFIPAddressMax = 24
	compactServerNameMax = 50
	compactRowLabelMax   = 18
)

// Graph is a group drawn as floating IPs (left) pointing at servers (right).
type Graph struct {
	// Compact is true for the compact graph, see buildCompactGraph.
	Compact       bool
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
	// Address is the IP address, shortened to fit, in the compact graph.
	Address GraphText
	// Accent is the path of the colored strip on the left of the node.
	Accent string
	// Level is the style level of the floating IP, following the health of the server it points at.
	Level Level
}

// GraphServer is a server node, with its checks drawn inside.
type GraphServer struct {
	GraphBox
	Server ServerView
	Label  string
	Level  Level
	// Accent is the path of the colored strip on the top of the node.
	Accent string
	// Lines are the lines of text under the name: the location and the IPs.
	Lines  []GraphText
	Checks []GraphCheck
	// Chart is the latency chart of the checks, nil if there are no results yet.
	Chart *Chart
	// Title is the tooltip of the node in the compact graph: the server's name, location and IPs.
	Title string
	// Rows are the rows of checks in the compact graph, a check's runs for each IP version share a row.
	Rows []GraphCheckRow
}

// GraphCheckRow is a row of checks in a server node of the compact graph: the runs of a check, side by side.
type GraphCheckRow struct {
	Y      int
	Label  string
	Title  string
	Checks []GraphCheck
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
	// Strip is where the check's most recent results are drawn, as bubbles. The script draws them from the
	// check's results in the page.
	Strip GraphStrip
}

// GraphStrip is a row of the most recent results of a check, drawn by the script: up to Max bubbles of radius R,
// Step apart, the newest at X.
type GraphStrip struct {
	X, Step, Max int
	R            float64
}

// GraphEdge is a line from a floating IP to a server.
type GraphEdge struct {
	Path  string
	Level Level
	// Pending is true for a reassignment that is about to happen (or would, for read-only groups).
	Pending bool
	// Default is true for the thin line to a floating IP's default target (where it points when every server is
	// healthy), drawn while it points elsewhere.
	Default bool
	// Ends are the nodes the line connects, see nodeID, so the page can highlight them together.
	Ends string
}

// nodeID identifies a node in the graph on the page: "fip-<ID>", "server-<ID>" or "outside".
func nodeID(kind, id string) string {
	return kind + "-" + id
}

func buildGraph(gv GroupView) Graph {
	return layoutGraph(gv, false)
}

// buildCompactGraph draws the group at a smaller scale, to fit groups with many servers and floating IPs.
func buildCompactGraph(gv GroupView) Graph {
	return layoutGraph(gv, true)
}

func layoutGraph(gv GroupView, compact bool) Graph {
	g := Graph{Width: graphWidth, Compact: compact}
	gap, fipH := nodeGap, fipHeight
	if compact {
		gap, fipH = compactNodeGap, compactFIPHeight
	}

	serverIndex := map[string]int{}
	for i, s := range gv.Servers {
		serverIndex[s.ID] = i
	}

	// Servers column.
	y := 0
	for _, s := range gv.Servers {
		var node GraphServer
		if compact {
			node = compactServerNode(s)
		} else {
			node = serverNode(s, gv.window)
		}
		node.X, node.Y = graphWidth-graphPadding-serverWidth, y
		node.Accent = accentTop(serverWidth)
		g.Servers = append(g.Servers, node)
		y += node.H + gap
	}
	if len(gv.Outside) > 0 {
		g.Outside = &GraphBox{X: graphWidth - graphPadding - serverWidth, Y: y, W: serverWidth, H: fipH}
		y += fipH + gap
	}
	rightHeight := max(0, y-gap)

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
		level := LevelUnknown
		if i, ok := serverIndex[f.TargetID]; ok {
			level = g.Servers[i].Level
		}
		node := GraphFloatingIP{
			GraphBox:       GraphBox{X: graphPadding, Y: y, W: fipWidth, H: fipH},
			FloatingIPView: f.FloatingIPView,
			Label:          truncate(f.Name, fipNameMax),
			Sub:            fipSub(f.FloatingIPView),
			Accent:         accentLeft(fipH),
			Level:          level,
		}
		if compact {
			node.Address = GraphText{Text: truncate(f.IP, compactFIPAddressMax), Full: f.IP}
			node.Label = truncate(f.Name, compactFIPLineMax-utf8.RuneCountInString(node.Address.Text))
		}
		g.FloatingIPs = append(g.FloatingIPs, node)
		y += fipH + gap
	}
	leftHeight := max(0, y-gap)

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

// serverNode is a server with its location and IPs, its checks with their recent results, and a latency chart.
func serverNode(s ServerView, window chartWindow) GraphServer {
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
		node.Checks = append(node.Checks, GraphCheck{
			CheckView: c,
			CX:        20,
			CY:        headHeight + j*checkRowHeight + 4,
			StreakX:   checkStreakX,
			SwatchX:   checkSwatchX,
			Label:     shortCheckLabel(c.Check),
			Title:     checkTitle(c),
			Strip:     GraphStrip{X: serverWidth - 14, Step: historyBubbleStep, Max: historyBubbles, R: historyBubbleRadius},
		})
	}
	height := headHeight + len(s.Checks)*checkRowHeight
	if chart := buildNodeChart(s.Checks, height+6, window); chart != nil {
		node.Chart = chart
		height = chart.Y + chart.H + 6
	}
	node.W, node.H = serverWidth, height+serverPadBottom
	return node
}

// compactServerNode is a server at a smaller scale: its name and status, and a row per check with its recent results.
// The runs of a check for each IP version share a row.
func compactServerNode(s ServerView) GraphServer {
	node := GraphServer{
		Server: s,
		Label:  truncate(s.Name, compactServerNameMax),
		Level:  s.Level,
		Title:  strings.Join(slices.DeleteFunc([]string{s.Name, s.Location, s.IPv4, s.IPv6}, isEmpty), " · "),
	}

	// Rows in the order of their first check.
	var rows [][]CheckView
	index := map[string]int{}
	for _, c := range s.Checks {
		id := cmp.Or(c.ConfigID, c.ID)
		i, ok := index[id]
		if !ok {
			i = len(rows)
			index[id] = i
			rows = append(rows, nil)
		}
		rows[i] = append(rows[i], c)
	}

	for i, checks := range rows {
		cy := compactServerHead + i*compactRowHeight + compactRowHeight/2
		row := GraphCheckRow{Y: cy, Label: truncate(checks[0].DisplayName, compactRowLabelMax), Title: checks[0].DisplayName}
		width := (compactRunsEnd - compactRunsX) / len(checks)
		for j, c := range checks {
			x := compactRunsX + j*width
			label := shortIPVersion(c.IPVersion)
			if c.IPVersion == "" {
				label = ""
			}
			row.Checks = append(row.Checks, GraphCheck{
				CheckView: c,
				CX:        x + 4,
				CY:        cy,
				Label:     label,
				Title:     strings.Join(slices.DeleteFunc([]string{checkTitle(c), c.Streak.Title}, isEmpty), " · "),
				Strip: GraphStrip{
					X:    x + width - 8,
					Step: compactBubbleStep,
					Max:  max(1, (width-compactRunLabelGap-8)/compactBubbleStep),
					R:    compactBubbleR,
				},
			})
		}
		node.Rows = append(node.Rows, row)
	}
	node.W, node.H = serverWidth, compactServerHead+len(rows)*compactRowHeight+compactServerPad
	return node
}

func isEmpty(s string) bool { return s == "" }

// checkTitle is the tooltip of a check in a server node: its state, and the last error or latency.
func checkTitle(c CheckView) string {
	title := fmt.Sprintf("%s: %s", checkLabel(c.Check), c.State)
	if c.LastError != "" {
		title += " · " + c.LastError
	} else if l := formatLatency(c.LastDuration); l != "" {
		title += " · " + l
	}
	return title
}

// buildEdges draws a line from every floating IP to the server it points at, a dashed one to the server it is
// about to be moved to, and a thin one to its default target if it points elsewhere. Lines into a server are spread
// over its left side, in the order of their sources.
func buildEdges(g Graph, serverIndex map[string]int) []GraphEdge {
	type edge struct {
		from      GraphBox
		to        *GraphBox
		ends      string
		level     Level
		pending   bool
		isDefault bool
	}
	var edges []edge
	for _, f := range g.FloatingIPs {
		fip := nodeID("fip", f.ID)
		toServer := func(i int) string { return fip + " " + nodeID("server", g.Servers[i].Server.ID) }
		if i, ok := serverIndex[f.TargetID]; ok {
			edges = append(edges, edge{from: f.GraphBox, to: &g.Servers[i].GraphBox, ends: toServer(i),
				level: g.Servers[i].Level})
		} else if f.TargetID != "" && g.Outside != nil {
			edges = append(edges, edge{from: f.GraphBox, to: g.Outside, ends: fip + " outside", level: LevelUnknown})
		}
		if i, ok := serverIndex[f.DefaultTargetID]; ok && f.DefaultTargetID != f.TargetID &&
			f.MovingToID != g.Servers[i].Server.ID {
			edges = append(edges, edge{from: f.GraphBox, to: &g.Servers[i].GraphBox, ends: toServer(i),
				level: LevelUnknown, isDefault: true})
		}
		if i, ok := serverIndex[f.MovingToID]; ok && f.MovingToID != "" {
			edges = append(edges, edge{from: f.GraphBox, to: &g.Servers[i].GraphBox, ends: toServer(i),
				level: LevelWarn, pending: true})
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
				Ends:    e.ends,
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
