package state

import "time"

// Listener is told about changes as the recorder sees them.
type Listener interface {
	// Changed is called after the state in the store changed.
	Changed()
	// Checked is called for every health check result, as it happens.
	Checked(e CheckEvent)
}

// CheckEvent is a single health check result, as it happens.
type CheckEvent struct {
	GroupID  string
	ServerID string
	// CheckID is the ID of the check, suffixed with the IP version (e.g. `health__ipv4`).
	CheckID  string
	At       time.Time
	OK       bool
	Duration time.Duration
	Error    string
}

type noopListener struct{}

func (noopListener) Changed()           {}
func (noopListener) Checked(CheckEvent) {}
