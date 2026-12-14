package dashboard

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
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

// largeChartXTicks is the number of intervals between the time labels of the large chart.
const largeChartXTicks = 4

// chartArea is where a chart is plotted, in the coordinates of the SVG it is drawn in.
type chartArea struct {
	X, Y, W, H int
}

// historyFunc returns the history of a check from since, in buckets of size.
type historyFunc func(key state.CheckKey, since time.Time, size time.Duration) []state.Bucket

// chartWindow is the period of time a chart shows, ending now, and the size of its buckets.
type chartWindow struct {
	Since, Until time.Time
	Size         time.Duration
}

// The window of the small charts: the last 15 minutes, by 10 seconds, so they keep up with the checks as they
// happen. The detail panel can show more.
const (
	smallChartSpan = 15 * time.Minute
	smallChartSize = state.LiveBucketSize
)

// chartRange is a period the detail panel can show, with the size of its buckets.
type chartRange struct {
	Name string
	Span time.Duration
	Size time.Duration
	// Per describes the size of the buckets, e.g. "per minute".
	Per string
}

// chartRanges are the ranges the detail panel can show, the first is the default.
//
//nolint:gochecknoglobals // Constant.
var chartRanges = []chartRange{
	{"15m", smallChartSpan, smallChartSize, "per 10 seconds"},
	{"1h", time.Hour, time.Minute, "per minute"},
	{"6h", 6 * time.Hour, 5 * time.Minute, "per 5 minutes"},
	{"24h", 24 * time.Hour, 15 * time.Minute, "per 15 minutes"},
	{"7d", 7 * 24 * time.Hour, time.Hour, "per hour"},
}

// chartRangeByName returns the chart range with the name, or the default range if there is none.
func chartRangeByName(name string) chartRange {
	for _, r := range chartRanges {
		if r.Name == name {
			return r
		}
	}
	return chartRanges[0]
}

func newChartWindow(now time.Time, span, size time.Duration) chartWindow {
	return chartWindow{Since: now.Add(-span), Until: now, Size: size}
}

// Chart is a latency chart of a server's checks over a window of time.
type Chart struct {
	// X, Y, W and H are the plot area.
	X, Y, W, H int
	// LabelY is the baseline of the labels above the plot, used in the graph.
	LabelY    int
	MaxLabel  string
	SpanLabel string
	// YTicks and XTicks are axis labels, used by the large chart.
	YTicks []ChartTick
	XTicks []ChartTick
	Series []ChartSeries
}

// ChartTick is an axis label at a position along the axis.
type ChartTick struct {
	Pos   float64
	Label string
	// At is the time of a label on the time axis, so the page can show it as a clock time instead.
	At time.Time
}

// ChartSeries is the latency of one check.
type ChartSeries struct {
	// Key is the check's key, which identifies its points in the page: see PointData.
	Key     string
	Color   string
	TipName string
	Label   string
	// Line is a smooth SVG path through the average latency of the passed results; failures don't have a
	// meaningful latency. Area is the same line closed along the bottom of the chart, for a light fill under it.
	Line   string
	Area   string
	Points []ChartPoint
	// size is the period of time of a point.
	size time.Duration
}

// PointData returns the points of the series, for the script to draw them and their tooltips: they are sent as JSON
// instead of as elements, which take several times the bytes, see ChartPointsData.
func (s ChartSeries) PointData() ChartPointsData {
	return ChartPointsData{Size: s.size, Points: s.Points}
}

// ChartPointsData is the points of a chart series as JSON.
type ChartPointsData struct {
	Size   time.Duration
	Points []ChartPoint
}

// MarshalJSON encodes the points with short keys, each point as a compact array: [unix seconds of the start of its
// bucket, number of results, failures, average latency, maximum latency, x, y on the line or null if none passed].
// f is the y of the failure diamonds, at the top of the chart.
func (d ChartPointsData) MarshalJSON() ([]byte, error) {
	round := func(f float64) float64 { return math.Round(f*10) / 10 }
	points := make([][]any, 0, len(d.Points))
	failY := 0.0
	for _, p := range d.Points {
		var y any
		if p.Passed() > 0 {
			y = round(p.LineY)
		}
		failY = round(p.FailY)
		points = append(points, []any{p.Start.Unix(), p.Count, p.Failures, p.AvgLabel, p.MaxLatency, round(p.CX), y})
	}
	//nolint:wrapcheck // Encoding plain values.
	return json.Marshal(struct {
		Size   int64   `json:"s"`
		FailY  float64 `json:"f"`
		Points [][]any `json:"p"`
	}{int64(d.Size / time.Second), failY, points})
}

// ChartPoint is a bucket of results in a chart: a point on the line if any passed, a diamond at the top if any
// failed.
type ChartPoint struct {
	state.Bucket
	// End is the end of the bucket's period.
	End        time.Time
	AvgLabel   string
	MaxLatency string
	CX         float64
	LineY      float64
	FailY      float64
}

// buildChart returns the latency chart of the checks over the window, plotted in the area. If the history doesn't
// go back as far as the window, the chart starts where the history does. It returns nil if the checks have no
// results in the window.
func buildChart(checks []CheckView, area chartArea, w chartWindow) *Chart {
	var maxLatency time.Duration
	var first time.Time
	for _, c := range checks {
		for _, b := range c.Buckets {
			if first.IsZero() || b.Start.Before(first) {
				first = b.Start
			}
			maxLatency = max(maxLatency, b.Avg())
		}
	}
	if first.IsZero() {
		return nil
	}
	if first.After(w.Since) {
		w.Since = first
	}
	if w.Until.Sub(w.Since) < time.Minute {
		w.Since = w.Until.Add(-time.Minute)
	}

	chart := &Chart{X: area.X, Y: area.Y, W: area.W, H: area.H}
	yMax := niceCeil(max(maxLatency, time.Millisecond))
	span := w.Until.Sub(w.Since)
	chart.MaxLabel = formatLatency(yMax)
	chart.SpanLabel = formatSpan(roundSpan(span))

	x := func(t time.Time) float64 {
		f := min(1, max(0, float64(t.Sub(w.Since))/float64(span)))
		return float64(chart.X) + float64(chart.W)*f
	}
	y := func(d time.Duration) float64 {
		return float64(chart.Y+chart.H) - float64(chart.H)*min(1, float64(d)/float64(yMax))
	}

	chart.YTicks = []ChartTick{
		{Pos: y(0), Label: "0"},
		{Pos: y(yMax / 2), Label: formatLatency(yMax / 2)},
		{Pos: y(yMax), Label: formatLatency(yMax)},
	}
	for i := range largeChartXTicks + 1 {
		t := w.Since.Add(span * time.Duration(i) / largeChartXTicks)
		label := "now"
		if ago := roundSpan(w.Until.Sub(t)); ago > 0 {
			label = formatSpan(ago) + " ago"
		}
		chart.XTicks = append(chart.XTicks, ChartTick{Pos: x(t), Label: label, At: t})
	}

	for _, c := range checks {
		series := ChartSeries{Key: c.Key, Color: c.Color, TipName: c.TipName, Label: checkLabel(c.Check), size: w.Size}
		var points []point
		for _, b := range c.Buckets {
			// A bucket is drawn in its middle, or at now for the bucket that is still filling.
			mid := b.Start.Add(w.Size / 2)
			if mid.After(w.Until) {
				mid = w.Until
			}
			p := ChartPoint{
				Bucket: b, End: b.Start.Add(w.Size), AvgLabel: formatLatency(b.Avg()),
				MaxLatency: formatLatency(b.Max), CX: x(mid), FailY: float64(chart.Y),
			}
			if b.Passed() > 0 {
				p.LineY = y(b.Avg())
				points = append(points, point{p.CX, p.LineY})
			}
			series.Points = append(series.Points, p)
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
func buildNodeChart(checks []CheckView, top int, w chartWindow) *Chart {
	chart := buildChart(checks, chartArea{
		X: chartLeft, Y: top + chartLabelHeight, W: serverWidth - chartLeft - chartRight, H: chartHeight,
	}, w)
	if chart != nil {
		chart.LabelY = top + 9
	}
	return chart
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

// roundSpan rounds a length of time shown in a label that is rendered again on every update, so the label doesn't
// change (and move what follows it) every second: to 10 seconds under a minute, else to the minute.
func roundSpan(d time.Duration) time.Duration {
	if d < time.Minute {
		return d.Round(10 * time.Second)
	}
	return d.Round(time.Minute)
}
