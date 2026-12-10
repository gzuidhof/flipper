package dashboard

import "github.com/gzuidhof/flipper/resource"

// Level is how a status is styled. The page uses it in class names, e.g. "lvl-warn".
type Level string

// The levels, from least to most severe.
const (
	LevelOK      Level = "ok"
	LevelUnknown Level = "unknown"
	LevelWarn    Level = "warn"
	LevelError   Level = "error"
)

// rank orders the levels by severity.
func (l Level) rank() int {
	switch l {
	case LevelError:
		return 3
	case LevelWarn:
		return 2
	case LevelUnknown:
		return 1
	default:
		return 0
	}
}

// statusLevel is the style level of a server status, or of a check state, which uses the same values.
func statusLevel(status string) Level {
	switch resource.Status(status) {
	case resource.StatusHealthy:
		return LevelOK
	case resource.StatusUnhealthy:
		return LevelError
	default:
		return LevelUnknown
	}
}
