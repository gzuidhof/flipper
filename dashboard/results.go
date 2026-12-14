package dashboard

import (
	"encoding/json"
	"slices"

	"github.com/gzuidhof/flipper/dashboard/state"
)

// ResultsData is a check's recent results for the tooltips of its history bars and bubbles. It is sent once per
// check, as JSON in the page, instead of on every bar and bubble; those only carry their index into Results.
type ResultsData struct {
	RiseThreshold uint64
	FallThreshold uint64
	// Errors are the distinct errors of the results, which refer to them by index.
	Errors  []string
	Results []ResultData
}

// ResultData is a single result. It is encoded as a compact array:
// [unix milliseconds, ok, latency, HTTP status code, state after, passes in a row, failures in a row, error index].
// The error index is -1 for results without an error.
type ResultData struct {
	state.Sample
	Latency string
	Error   int
}

// MarshalJSON encodes the result as a compact array.
func (r ResultData) MarshalJSON() ([]byte, error) {
	//nolint:wrapcheck // Encoding plain values.
	return json.Marshal([]any{
		r.At.UnixMilli(), r.OK, r.Latency, r.StatusCode, r.State, r.Rise, r.Fall, r.Error,
	})
}

// MarshalJSON encodes the results with short keys.
func (d ResultsData) MarshalJSON() ([]byte, error) {
	//nolint:wrapcheck // Encoding plain values.
	return json.Marshal(struct {
		Rise    uint64       `json:"rt"`
		Fall    uint64       `json:"ft"`
		Errors  []string     `json:"e"`
		Results []ResultData `json:"r"`
	}{d.RiseThreshold, d.FallThreshold, d.Errors, d.Results})
}

func buildResultsData(c state.Check) ResultsData {
	d := ResultsData{RiseThreshold: c.RiseThreshold, FallThreshold: c.FallThreshold, Errors: []string{}}
	for _, s := range c.History {
		r := ResultData{Sample: s, Latency: formatLatency(s.Duration), Error: -1}
		if s.Error != "" {
			r.Error = slices.Index(d.Errors, s.Error)
			if r.Error < 0 {
				r.Error = len(d.Errors)
				d.Errors = append(d.Errors, s.Error)
			}
		}
		d.Results = append(d.Results, r)
	}
	return d
}
