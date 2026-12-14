package state

import (
	"github.com/gzuidhof/flipper/plan"
	"github.com/gzuidhof/flipper/resource"
)

// defaultTargets returns the server each floating IP points at when every server is healthy: its default target,
// by floating IP ID. It asks the planner where the floating IPs would go if all servers were healthy and none of the
// floating IPs were assigned yet. Floating IPs that point at servers outside the group are left out, flipper
// doesn't move them.
func defaultTargets(s plan.State) map[string]string {
	servers := make([]*resource.WithStatus[resource.Server], 0, len(s.Servers))
	for _, srv := range s.Servers {
		servers = append(servers, resource.NewWithStatus(srv.Resource, resource.State{Status: resource.StatusHealthy}))
	}
	flips := make([]resource.FloatingIP, 0, len(s.FloatingIPs))
	for _, f := range s.FloatingIPs {
		if _, inGroup := s.Servers[f.CurrentTarget]; f.CurrentTarget != "" && !inGroup {
			continue
		}
		f.CurrentTarget = ""
		flips = append(flips, f)
	}

	targets := make(map[string]string, len(flips))
	for _, a := range plan.New(plan.NewState(flips, servers)).Actions {
		targets[a.FloatingIPID] = a.ServerID
	}
	return targets
}
