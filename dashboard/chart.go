package dashboard

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// Chart layout inside a server node, in SVG user units.
const (
	chartLeft        = 14
	chartRight       = 14
	chartLabelHeight = 14
	chartHeight      = 40
)

// Chart is a latency chart of a server's checks over the time their history covers.
// Coordinates are relative to the server node.
type Chart struct {
	// X, Y, W and H are the plot area.
	X, Y, W, H int
	// LabelY is the baseline of the labels above the plot.
	LabelY    int
	MaxLabel  string
	SpanLabel string
	Series    []ChartSeries
}

// ChartSeries is the latency of one check.
type ChartSeries struct {
	Color   string
	TipName string
	// Points is the polyline through the passed results; failures don't have a meaningful latency.
	Points  string
	Samples []ChartPoint
}

// ChartPoint is a result in the chart. Failures are drawn at the top.
type ChartPoint struct {
	SampleView
	CX, CY float64
}

// buildChart returns the chart for the checks, with its labels starting at top. It returns nil if there are no
// results yet.
func buildChart(checks []CheckView, top int) *Chart {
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

	chart := &Chart{
		X: chartLeft, Y: top + chartLabelHeight, W: serverWidth - chartLeft - chartRight, H: chartHeight,
		LabelY: top + 9,
	}
	yMax := niceCeil(max(maxLatency, time.Millisecond))
	chart.MaxLabel = formatLatency(yMax)
	chart.SpanLabel = formatSpan(last.Sub(first))

	span := last.Sub(first)
	x := func(t time.Time) float64 {
		if span <= 0 {
			return float64(chart.X + chart.W)
		}
		return float64(chart.X) + float64(chart.W)*float64(t.Sub(first))/float64(span)
	}
	y := func(d time.Duration) float64 {
		return float64(chart.Y+chart.H) - float64(chart.H)*min(1, float64(d)/float64(yMax))
	}

	for _, c := range checks {
		series := ChartSeries{Color: c.Color, TipName: c.TipName}
		var points []string
		for _, s := range c.Samples {
			p := ChartPoint{SampleView: s, CX: x(s.At), CY: float64(chart.Y)}
			if s.OK {
				p.CY = y(s.Duration)
				points = append(points, fmt.Sprintf("%.1f,%.1f", p.CX, p.CY))
			}
			series.Samples = append(series.Samples, p)
		}
		series.Points = strings.Join(points, " ")
		chart.Series = append(chart.Series, series)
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

// formatSpan formats the time the chart covers, e.g. "45s" or "2m 10s".
func formatSpan(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}
