package dashboard

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// Certificates that expire within these periods are flagged, the same as the warnings the checks log.
const (
	certWarnWithin  = 14 * 24 * time.Hour
	certErrorWithin = 7 * 24 * time.Hour
)

// Cert is the certificate of a check's last TLS connection.
type Cert struct {
	Expires time.Time
	// Level is "ok", "warn" (expires within 14 days) or "error" (within 7 days, or expired).
	Level string
	// Label is short, e.g. "cert 23d"; Left says how long it is valid, e.g. "23 days" or "expired"; Title says
	// when it expires.
	Label string
	Left  string
	Title string
}

// certFor returns the certificate of the check, nil if the check doesn't use TLS.
func certFor(c state.Check, now time.Time) *Cert {
	if c.TLSNotAfter.IsZero() {
		return nil
	}
	left := c.TLSNotAfter.Sub(now)
	days := int(left.Hours() / 24)
	cert := &Cert{Expires: c.TLSNotAfter, Level: "ok", Label: fmt.Sprintf("cert %dd", days), Left: plural(days, "day")}
	if days == 0 {
		cert.Left = fmt.Sprintf("%d hours", int(left.Hours()))
	}
	switch {
	case left <= 0:
		cert.Level, cert.Label, cert.Left = "error", "cert expired", "expired"
		cert.Title = "The certificate expired on " + c.TLSNotAfter.UTC().Format("2 Jan 2006 15:04 UTC")
		return cert
	case left < certErrorWithin:
		cert.Level = "error"
	case left < certWarnWithin:
		cert.Level = "warn"
	}
	cert.Title = fmt.Sprintf("The certificate expires on %s, in %s",
		c.TLSNotAfter.UTC().Format("2 Jan 2006 15:04 UTC"), plural(days, "day"))
	return cert
}

// Availability is shown over the last day, and in the detail panel also over the last week.
const (
	availabilitySpan = 24 * time.Hour
	weekSpan         = 7 * 24 * time.Hour
)

// Availability is the share of check results that passed over a period of time.
type Availability struct {
	Passed int
	Count  int
	// Since is when the period starts: 24 hours ago, or when the history starts if that is later.
	Since   time.Time
	Until   time.Time
	Percent string
	// Level is "ok", "warn" (below 99%) or "error" (below 95%).
	Level string
}

// Span describes the period, e.g. "24h" or "3h 10m".
func (a Availability) Span() string {
	return formatSpan(a.Until.Sub(a.Since).Round(time.Minute))
}

func (a *Availability) add(o *Availability) {
	if o == nil {
		return
	}
	a.Passed += o.Passed
	a.Count += o.Count
	if a.Since.IsZero() || o.Since.Before(a.Since) {
		a.Since = o.Since
	}
	a.Until = o.Until
}

// finish sets the percentage and level, and returns nil if there are no results.
func (a *Availability) finish() *Availability {
	if a.Count == 0 {
		return nil
	}
	ratio := float64(a.Passed) / float64(a.Count)
	a.Percent = "100%"
	if a.Passed < a.Count {
		// Rounded down, so it never shows 100% while something failed.
		a.Percent = strconv.FormatFloat(math.Floor(ratio*1000)/10, 'f', 1, 64) + "%"
	}
	a.Level = "ok"
	switch {
	case ratio < 0.95:
		a.Level = "error"
	case ratio < 0.99:
		a.Level = "warn"
	}
	return a
}

// availabilityFor returns the availability of a check over the span up to now, nil if it has no results.
func availabilityFor(hist historyFunc, key state.CheckKey, now time.Time, span time.Duration) *Availability {
	if hist == nil {
		return nil
	}
	since := now.Add(-span)
	hours := hist(key, since, time.Hour)
	if len(hours) == 0 {
		return nil
	}
	a := &Availability{Since: since, Until: now}
	for _, b := range hours {
		a.Passed += b.Passed()
		a.Count += b.Count
	}
	// The history may start later than 24 hours ago. The hour buckets only tell the hour it starts in: look up the
	// minute in that hour.
	if first := hours[0].Start; first.After(since) {
		a.Since = first
		if minutes := hist(key, first, state.BucketSize); len(minutes) > 0 {
			a.Since = minutes[0].Start
		}
	}
	return a.finish()
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
