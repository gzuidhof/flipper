// Helpers that format values for display, shared by the list view, the graph, the plans and the detail panel.

package dashboard

import (
	"fmt"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// checkLabel is the name of a check, with its IP version.
func checkLabel(c state.Check) string {
	if c.IPVersion == "" {
		return c.DisplayName
	}
	return c.DisplayName + " " + shortIPVersion(c.IPVersion)
}

// shortIPVersion shortens an IP version for labels, e.g. "ipv4" to "v4".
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

// statusLevel is the style level of a server or check status.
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

// formatLatency formats the duration of a check briefly, e.g. "4.2 ms", or empty if it is not known.
func formatLatency(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < 100*time.Microsecond:
		return "<0.1 ms"
	case d < 10*time.Millisecond:
		return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	default:
		return fmt.Sprintf("%.2f s", d.Seconds())
	}
}

// formatSpan formats a length of time briefly, e.g. "45s", "2m 10s", "5m", "1h" or "6d 23h".
func formatSpan(d time.Duration) string {
	d = max(0, d.Round(time.Second))
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case d >= 48*time.Hour && h%24 == 0:
		return fmt.Sprintf("%dd", h/24)
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd %dh", h/24, h%24)
	case d < time.Minute:
		return fmt.Sprintf("%ds", s)
	case d < time.Hour && s == 0:
		return fmt.Sprintf("%dm", m)
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", m, s)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dh %dm", h, m)
	}
}

// plural returns n with the word, in plural unless n is 1, e.g. "3 days".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// truncate shortens s to n characters, ending in an ellipsis if it was cut.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
