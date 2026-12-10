package dashboard

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// Chart layout inside a graph server node, in SVG user units.
const (
	chartLeft        = 14
	chartRight       = 14
	chartLabelHeight = 14
	chartHeight      = 40
)

// Chart sizes outside the graph. The mini chart in the list view is stretched to the width of its card.
//
//nolint:gochecknoglobals // Constant.
var (
	miniChartArea  = chartArea{X: 0, Y: 2, W: 300, H: 30}
	largeChartArea = chartArea{X: 48, Y: 10, W: 480, H: 170}
)

// Sizes of the SVG viewBox of the mini and large charts.
const (
	miniChartViewW, miniChartViewH   = 300, 34
	largeChartViewW, largeChartViewH = 560, 206
	largeChartXTicks                 = 4
)

// chartArea is where a chart is plotted, in the coordinates of the SVG it is drawn in.
type chartArea struct {
	X, Y, W, H int
}

// Chart is a latency chart of a server's checks over the time their history covers.
type Chart struct {
	// X, Y, W and H are the plot area.
	X, Y, W, H int
	// LabelY is the baseline of the labels above the plot, used in the graph.
	LabelY    int
	MaxLabel  string
	SpanLabel string
	// YTicks and XTicks are axis labels, used by the large chart. XTicks are only set when the chart has a time
	// to be relative to.
	YTicks []ChartTick
	XTicks []ChartTick
	Series []ChartSeries
}

// ChartTick is an axis label at a position along the axis.
type ChartTick struct {
	Pos   float64
	Label string
}

// ChartSeries is the latency of one check.
type ChartSeries struct {
	Color   string
	TipName string
	Label   string
	// Line is a smooth SVG path through the passed results; failures don't have a meaningful latency.
	// Area is the same line closed along the bottom of the chart, for a light fill under it.
	Line    string
	Area    string
	Samples []ChartPoint
}

// ChartPoint is a result in the chart. Failures are drawn at the top.
type ChartPoint struct {
	SampleView
	CX, CY float64
}

// buildChart returns the latency chart for the checks, plotted in the area. Times on the x axis are labeled
// relative to now, unless now is zero. It returns nil if there are no results yet.
func buildChart(checks []CheckView, area chartArea, now time.Time) *Chart {
	var first, last time.Time
	var maxLatency time.Duration
	for _, c := range checks {
		for _, s := range c.Samples {
			if first.IsZero() || s.At.Before(first) {
				first = s.At
			}
			if s.At.After(last) {
				last = s.At
			}
			if s.OK {
				maxLatency = max(maxLatency, s.Duration)
			}
		}
	}
	if first.IsZero() {
		return nil
	}

	chart := &Chart{X: area.X, Y: area.Y, W: area.W, H: area.H}
	yMax := niceCeil(max(maxLatency, time.Millisecond))
	span := last.Sub(first)
	chart.MaxLabel = formatLatency(yMax)
	chart.SpanLabel = formatSpan(span)

	x := func(t time.Time) float64 {
		if span <= 0 {
			return float64(chart.X + chart.W)
		}
		return float64(chart.X) + float64(chart.W)*float64(t.Sub(first))/float64(span)
	}
	y := func(d time.Duration) float64 {
		return float64(chart.Y+chart.H) - float64(chart.H)*min(1, float64(d)/float64(yMax))
	}

	chart.YTicks = []ChartTick{
		{Pos: y(0), Label: "0"},
		{Pos: y(yMax / 2), Label: formatLatency(yMax / 2)},
		{Pos: y(yMax), Label: formatLatency(yMax)},
	}
	if !now.IsZero() {
		ticks := largeChartXTicks
		if span <= 0 {
			ticks = 0
		}
		for i := range ticks + 1 {
			t := first.Add(span * time.Duration(i) / time.Duration(max(1, ticks)))
			label := "now"
			if ago := now.Sub(t); ago >= time.Second {
				label = formatSpan(ago) + " ago"
			}
			chart.XTicks = append(chart.XTicks, ChartTick{Pos: x(t), Label: label})
		}
	}

	for _, c := range checks {
		series := ChartSeries{Color: c.Color, TipName: c.TipName, Label: checkLabel(c.Check)}
		var points []point
		for _, s := range c.Samples {
			p := ChartPoint{SampleView: s, CX: x(s.At), CY: float64(chart.Y)}
			if s.OK {
				p.CY = y(s.Duration)
				points = append(points, point{p.CX, p.CY})
			}
			series.Samples = append(series.Samples, p)
		}
		series.Line = smoothPath(points)
		if len(points) > 1 {
			bottom := float64(chart.Y + chart.H)
			series.Area = fmt.Sprintf("%s L%.1f %.1f L%.1f %.1f Z",
				series.Line, points[len(points)-1].x, bottom, points[0].x, bottom)
		}
		chart.Series = append(chart.Series, series)
	}
	return chart
}

// buildNodeChart returns the chart drawn inside a graph server node, with its labels starting at top.
func buildNodeChart(checks []CheckView, top int) *Chart {
	chart := buildChart(checks, chartArea{
		X: chartLeft, Y: top + chartLabelHeight, W: serverWidth - chartLeft - chartRight, H: chartHeight,
	}, time.Time{})
	if chart != nil {
		chart.LabelY = top + 9
	}
	return chart
}

// niceCeil rounds a duration up to 1, 2 or 5 times a power of ten (in nanoseconds), for a readable axis.
func niceCeil(d time.Duration) time.Duration {
	exp := math.Pow(10, math.Floor(math.Log10(float64(d))))
	for _, m := range []float64{1, 2, 5, 10} {
		if float64(d) <= m*exp {
			return time.Duration(m * exp)
		}
	}
	return d
}

// formatSpan formats a length of time briefly, e.g. "45s" or "2m 10s".
func formatSpan(d time.Duration) string {
	d = max(0, d.Round(time.Second))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

type point struct{ x, y float64 }

// smoothPath returns an SVG path through the points (ordered by x) using monotone cubic interpolation: the curve
// is smooth, but never overshoots between two points, so it doesn't suggest latencies below zero or above a peak.
func smoothPath(pts []point) string {
	if len(pts) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "M%.1f %.1f", pts[0].x, pts[0].y)
	if len(pts) == 1 {
		return b.String()
	}

	// Slopes between the points, and the tangent at each point.
	n := len(pts)
	slopes := make([]float64, n-1)
	for i := range n - 1 {
		if dx := pts[i+1].x - pts[i].x; dx != 0 {
			slopes[i] = (pts[i+1].y - pts[i].y) / dx
		}
	}
	tangents := make([]float64, n)
	tangents[0], tangents[n-1] = slopes[0], slopes[n-2]
	for i := 1; i < n-1; i++ {
		s0, s1 := slopes[i-1], slopes[i]
		if s0*s1 <= 0 {
			continue // A peak or valley: flat, so the curve doesn't overshoot it.
		}
		h0, h1 := pts[i].x-pts[i-1].x, pts[i+1].x-pts[i].x
		avg := (s0*h1 + s1*h0) / (h0 + h1)
		tangents[i] = math.Copysign(min(math.Abs(s0), math.Abs(s1), math.Abs(avg)/2)*2, s0)
	}

	for i := range n - 1 {
		dx := (pts[i+1].x - pts[i].x) / 3
		fmt.Fprintf(&b, " C%.1f %.1f %.1f %.1f %.1f %.1f",
			pts[i].x+dx, pts[i].y+dx*tangents[i],
			pts[i+1].x-dx, pts[i+1].y-dx*tangents[i+1],
			pts[i+1].x, pts[i+1].y)
	}
	return b.String()
}
