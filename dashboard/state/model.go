// Package state keeps what the dashboard knows about the monitored groups: a snapshot of every group and a log of
// events. The Recorder turns what the monitor does into that state and writes it to a Store, which is the only way
// the rest of the dashboard reads it. Swap the MemoryStore for a persistent Store to keep the state across restarts.
package state

import (
	"slices"
	"strings"
	"time"
)

// Group is a snapshot of what flipper knows about a monitored group.
type Group struct {
	ID           string        `json:"id"`
	DisplayName  string        `json:"display_name"`
	Provider     string        `json:"provider"`
	ReadOnly     bool          `json:"read_only"`
	PollInterval time.Duration `json:"poll_interval"`
	StartedAt    time.Time     `json:"started_at"`
	UpdatedAt    time.Time     `json:"updated_at"`

	// CheckConfigs are the health checks configured for the group.
	CheckConfigs []CheckConfig `json:"check_configs"`

	// LastPoll is the time of the last attempt to poll the provider.
	LastPoll time.Time `json:"last_poll"`
	// PollError is the error of the last poll, empty if it succeeded.
	PollError string `json:"poll_error,omitempty"`
	// PollErrorSince is when polling started failing.
	PollErrorSince time.Time `json:"poll_error_since,omitzero"`

	// NotifyError is the error of the last notification the monitor tried to send, empty if it was sent.
	NotifyError string `json:"notify_error,omitempty"`
	// NotifyErrorSince is when sending notifications started failing.
	NotifyErrorSince time.Time `json:"notify_error_since,omitzero"`

	// HasResources is true once the resources were received at least once.
	HasResources bool         `json:"has_resources"`
	Servers      []Server     `json:"servers"`
	FloatingIPs  []FloatingIP `json:"floating_ips"`

	// PendingActions are the reassignments the monitor currently wants to make.
	// Empty when every floating IP is where it should be.
	PendingActions []Action `json:"pending_actions"`
	// Plans are the most recent plans that were executed or are executing, oldest first.
	Plans []PlanRecord `json:"plans"`
}

// CheckConfig is the configuration of a health check, as far as it is useful to show.
type CheckConfig struct {
	ID          string        `json:"id"`
	DisplayName string        `json:"display_name"`
	Type        string        `json:"type"`
	Method      string        `json:"method"`
	Host        string        `json:"host,omitempty"`
	Port        uint          `json:"port"`
	Path        string        `json:"path"`
	Interval    time.Duration `json:"interval"`
	Timeout     time.Duration `json:"timeout"`
	Rise        uint64        `json:"rise"`
	Fall        uint64        `json:"fall"`
}

// Server is a server in a group and its health.
type Server struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	URL           string `json:"url,omitempty"`
	Location      string `json:"location"`
	NetworkZone   string `json:"network_zone"`
	ResourceIndex int    `json:"resource_index"`
	IPv4          string `json:"ipv4,omitempty"`
	IPv6          string `json:"ipv6,omitempty"`

	// Status is "healthy", "unhealthy" or "unknown".
	Status      string    `json:"status"`
	StatusSince time.Time `json:"status_since,omitzero"`

	Checks []Check `json:"checks"`
	// Incidents are the periods the server was unhealthy, oldest first, for IncidentRetention.
	Incidents []Incident `json:"incidents,omitempty"`
}

// Incidents are kept for IncidentRetention, and at most maxIncidents per server.
const (
	IncidentRetention = HistoryRetention
	maxIncidents      = 50
)

// Incident is a period a server was unhealthy.
type Incident struct {
	Start time.Time `json:"start"`
	// End is when the server was healthy again, zero while it still isn't.
	End time.Time `json:"end,omitzero"`
	// Failing are the checks that were failing when the server became unhealthy, with their errors.
	Failing []string `json:"failing,omitempty"`
}

// startIncident records that the server became unhealthy, and forgets incidents that ended too long ago.
func (s *Server) startIncident(at time.Time, failing []string) {
	s.endIncident(at) // An incident still open (e.g. its end wasn't seen) ends here.
	s.Incidents = append(s.Incidents, Incident{Start: at, Failing: failing})
	cutoff := at.Add(-IncidentRetention)
	s.Incidents = slices.DeleteFunc(s.Incidents, func(i Incident) bool { return !i.End.IsZero() && i.End.Before(cutoff) })
	if over := len(s.Incidents) - maxIncidents; over > 0 {
		s.Incidents = slices.Delete(s.Incidents, 0, over)
	}
}

// endIncident records that the server is healthy again, ending the incident that is still open, if any.
func (s *Server) endIncident(at time.Time) {
	if n := len(s.Incidents); n > 0 && s.Incidents[n-1].End.IsZero() {
		s.Incidents[n-1].End = at
	}
}

// Check is the state of a single health check against a single server address.
type Check struct {
	// ID is the ID of the check, suffixed with the IP version (e.g. `health__ipv4`).
	ID          string `json:"id"`
	ConfigID    string `json:"config_id"`
	DisplayName string `json:"display_name"`
	IPVersion   string `json:"ip_version,omitempty"`

	// State is "healthy", "unhealthy" or "unknown".
	State string `json:"state"`
	// Rise and Fall are the current number of passes and failures in a row.
	Rise uint64 `json:"rise"`
	Fall uint64 `json:"fall"`
	// RiseThreshold and FallThreshold are the passes and failures in a row needed to change the state.
	RiseThreshold uint64 `json:"rise_threshold"`
	FallThreshold uint64 `json:"fall_threshold"`

	LastRun      time.Time     `json:"last_run"`
	LastDuration time.Duration `json:"last_duration"`
	LastError    string        `json:"last_error,omitempty"`
	StatusCode   int           `json:"status_code,omitempty"`
	// TLSNotAfter is when the certificate of the last TLS connection expires, zero if the check never used TLS.
	TLSNotAfter time.Time `json:"tls_not_after,omitzero"`

	// History is the most recent results, oldest first.
	History []Sample `json:"history"`
}

// Sample is a single health check result.
type Sample struct {
	At         time.Time     `json:"at"`
	OK         bool          `json:"ok"`
	Duration   time.Duration `json:"duration"`
	StatusCode int           `json:"status_code,omitempty"`
	Error      string        `json:"error,omitempty"`
	// State is the state of the check after this result, which can lag behind because of rise and fall.
	State string `json:"state"`
	// Rise and Fall are the number of passes and failures in a row, including this result.
	Rise uint64 `json:"rise"`
	Fall uint64 `json:"fall"`
}

// FloatingIP is a floating IP in a group.
type FloatingIP struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	IP            string `json:"ip"`
	URL           string `json:"url,omitempty"`
	Location      string `json:"location"`
	NetworkZone   string `json:"network_zone"`
	ResourceIndex int    `json:"resource_index"`
	// TargetID is the ID of the server the floating IP points at, empty if unassigned.
	TargetID string `json:"target_id,omitempty"`
	// DefaultTargetID is the ID of the server the floating IP points at when every server is healthy, empty if it
	// has none.
	DefaultTargetID string `json:"default_target_id,omitempty"`
}

// Action is a reassignment of a floating IP to a server. Names are resolved when the action is recorded.
type Action struct {
	FloatingIPID   string `json:"floating_ip_id"`
	FloatingIPName string `json:"floating_ip_name"`
	IP             string `json:"ip"`
	FromServerID   string `json:"from_server_id,omitempty"`
	FromServerName string `json:"from_server_name,omitempty"`
	ServerID       string `json:"server_id"`
	ServerName     string `json:"server_name"`
}

// PlanRecord is a plan that was executed.
type PlanRecord struct {
	ID      string     `json:"id"`
	Status  PlanStatus `json:"status"`
	Started time.Time  `json:"started"`
	// Duration is how long the plan took, zero while it is executing.
	Duration time.Duration `json:"duration"`
	// Actions are resolved when the plan starts, so they describe where the floating IPs pointed before.
	Actions []Action `json:"actions"`
	Error   string   `json:"error,omitempty"`
}

// PlanStatus is the status of a plan that was handed to the provider.
type PlanStatus string

// Plan statuses.
const (
	PlanExecuting PlanStatus = "executing"
	PlanExecuted  PlanStatus = "executed"
	PlanFailed    PlanStatus = "failed"
)

// LastPlan returns the most recent plan, nil if there is none.
func (g Group) LastPlan() *PlanRecord {
	if len(g.Plans) == 0 {
		return nil
	}
	return &g.Plans[len(g.Plans)-1]
}

// Level is the severity of an event.
type Level string

// Event levels.
const (
	LevelInfo    Level = "info"
	LevelSuccess Level = "success"
	LevelWarning Level = "warning"
	LevelError   Level = "error"
)

// Event is something noteworthy that happened, shown in the activity log.
type Event struct {
	// Seq is assigned by the store, it increases with every event.
	Seq       uint64    `json:"seq"`
	Time      time.Time `json:"time"`
	GroupID   string    `json:"group_id"`
	GroupName string    `json:"group_name"`
	Level     Level     `json:"level"`
	Message   string    `json:"message"`
	Detail    string    `json:"detail,omitempty"`
	// ServerID and ServerName are the server the event is about, if any, so the page can link to it.
	ServerID   string `json:"server_id,omitempty"`
	ServerName string `json:"server_name,omitempty"`
}

// EventMessage is an event's message split around the name of its server, so the page can link the name.
type EventMessage struct {
	Before string
	// Server is the server's name, empty if the event is about no server or the message doesn't mention it.
	Server string
	After  string
}

// MessageParts splits the message around the first mention of the event's server.
func (e Event) MessageParts() EventMessage {
	if e.ServerID == "" || e.ServerName == "" {
		return EventMessage{Before: e.Message}
	}
	before, after, ok := strings.Cut(e.Message, e.ServerName)
	if !ok {
		return EventMessage{Before: e.Message}
	}
	return EventMessage{Before: before, Server: e.ServerName, After: after}
}

// IsProblem returns true for warnings and errors.
func (e Event) IsProblem() bool {
	return e.Level == LevelWarning || e.Level == LevelError
}

// Clone returns a deep copy of the group, so it can be handed out without sharing memory.
func (g Group) Clone() Group {
	g.CheckConfigs = slices.Clone(g.CheckConfigs)
	g.FloatingIPs = slices.Clone(g.FloatingIPs)
	g.PendingActions = slices.Clone(g.PendingActions)
	g.Servers = slices.Clone(g.Servers)
	for i := range g.Servers {
		g.Servers[i].Checks = slices.Clone(g.Servers[i].Checks)
		for j := range g.Servers[i].Checks {
			g.Servers[i].Checks[j].History = slices.Clone(g.Servers[i].Checks[j].History)
		}
		g.Servers[i].Incidents = slices.Clone(g.Servers[i].Incidents)
		for j := range g.Servers[i].Incidents {
			g.Servers[i].Incidents[j].Failing = slices.Clone(g.Servers[i].Incidents[j].Failing)
		}
	}
	g.Plans = slices.Clone(g.Plans)
	for i := range g.Plans {
		g.Plans[i].Actions = slices.Clone(g.Plans[i].Actions)
	}
	return g
}

func (g *Group) server(id string) *Server {
	for i := range g.Servers {
		if g.Servers[i].ID == id {
			return &g.Servers[i]
		}
	}
	return nil
}

func (g *Group) floatingIP(id string) *FloatingIP {
	for i := range g.FloatingIPs {
		if g.FloatingIPs[i].ID == id {
			return &g.FloatingIPs[i]
		}
	}
	return nil
}

func (g *Group) plan(id string) *PlanRecord {
	for i := range g.Plans {
		if g.Plans[i].ID == id {
			return &g.Plans[i]
		}
	}
	return nil
}

// ServerName returns the name of the server with the given ID, the ID if the server is unknown, or "" for "".
func (g *Group) ServerName(id string) string {
	if id == "" {
		return ""
	}
	if s := g.server(id); s != nil {
		return s.Name
	}
	return id
}

// CheckConfig returns the configuration of the check with the given ID, or nil if there is none.
func (g *Group) CheckConfig(id string) *CheckConfig {
	for i := range g.CheckConfigs {
		if g.CheckConfigs[i].ID == id {
			return &g.CheckConfigs[i]
		}
	}
	return nil
}
