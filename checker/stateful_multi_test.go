package checker

import (
	"context"
	"testing"

	"github.com/gzuidhof/flipper/check"
	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/stretchr/testify/assert"
)

type fakeCheck struct{ id string }

func (f fakeCheck) Check(context.Context) check.HTTPCheckResult { return check.HTTPCheckResult{} }
func (f fakeCheck) Config() cfgmodel.HealthCheckConfig          { return cfgmodel.HealthCheckConfig{ID: f.id} }

func TestStatefulMultiWorstState(t *testing.T) {
	t.Parallel()

	update := func(id string, state State) StatefulUpdate[check.HTTPCheckResult] {
		return StatefulUpdate[check.HTTPCheckResult]{ID: id, State: state}
	}

	tests := []struct {
		name    string
		updates []StatefulUpdate[check.HTTPCheckResult]
		want    State
	}{
		{"nothing reported", nil, StateUnknown},
		{"only some reported healthy", []StatefulUpdate[check.HTTPCheckResult]{update("a", StateHealthy)}, StateUnknown},
		{"one reported unhealthy", []StatefulUpdate[check.HTTPCheckResult]{update("a", StateUnhealthy)}, StateUnhealthy},
		{"all healthy", []StatefulUpdate[check.HTTPCheckResult]{
			update("a", StateHealthy), update("b", StateHealthy),
		}, StateHealthy},
		{"all reported, one unknown", []StatefulUpdate[check.HTTPCheckResult]{
			update("a", StateHealthy), update("b", StateUnknown),
		}, StateUnknown},
		{"all reported, one unhealthy", []StatefulUpdate[check.HTTPCheckResult]{
			update("a", StateUnknown), update("b", StateUnhealthy),
		}, StateUnhealthy},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := NewStatefulMultiCheck[check.HTTPCheckResult]([]Check[check.HTTPCheckResult]{
				fakeCheck{"a"}, fakeCheck{"b"},
			})
			for _, u := range tt.updates {
				c.lastUpdates[u.ID] = u
			}
			assert.Equal(t, tt.want, c.worstState())
		})
	}
}
