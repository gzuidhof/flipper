package plan

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/gzuidhof/flipper/resource"
	"github.com/stretchr/testify/assert"
)

// servers is helper function to create a slice of servers with the given status.
// The ID is also used as the resource index.
func servers(state resource.Status, location, networkZone string, ids ...int64) []*resource.WithStatus[resource.Server] {
	servers := make([]*resource.WithStatus[resource.Server], len(ids))
	for idx, id := range ids {
		serv := resource.Server{
			ServerName:    fmt.Sprintf("mock-server-%d", id),
			MockID:        id,
			Location:      location,
			NetworkZone:   networkZone,
			Provider:      resource.ProviderNameMock,
			ResourceIndex: int(id),
		}

		servers[idx] = resource.NewWithStatus(serv, resource.State{Status: state})
	}
	return servers
}

// unindexed removes the resource index from servers.
func unindexed(servs []*resource.WithStatus[resource.Server]) []*resource.WithStatus[resource.Server] {
	for i, s := range servs {
		serv := s.Resource
		serv.ResourceIndex = -1
		servs[i] = resource.NewWithStatus(serv, resource.State{Status: s.Status()})
	}
	return servs
}

var (
	v4 = netip.MustParseAddr("192.0.2.1")
	v6 = netip.MustParseAddr("2001:db8::1")
)

func TestPlan(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		servers      []*resource.WithStatus[resource.Server]
		floatingIPs  []resource.FloatingIP
		expectedPlan Plan
	}{
		{
			name:    "no_changes",
			servers: servers(resource.StatusHealthy, "nbg1", "eu-central", 1, 2, 3),
			floatingIPs: []resource.FloatingIP{
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-1"},
				{Provider: resource.ProviderNameMock, MockID: 2, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "2", FloatingIPName: "floating-ip-2"},
				{Provider: resource.ProviderNameMock, MockID: 3, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "3", FloatingIPName: "floating-ip-3"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{},
			},
		},
		{
			name:    "spread", // spread the floating IPs across the servers
			servers: servers(resource.StatusHealthy, "nbg1", "eu-central", 1, 2, 3),
			floatingIPs: []resource.FloatingIP{ // They start out all on server 1
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-1"},
				{Provider: resource.ProviderNameMock, MockID: 2, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-2"},
				{Provider: resource.ProviderNameMock, MockID: 3, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-3"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{
					{ServerID: "2", FloatingIPID: "2"},
					{ServerID: "3", FloatingIPID: "3"},
				},
			},
		},
		{
			name:    "spread_looparound",
			servers: servers(resource.StatusHealthy, "nbg1", "eu-central", 1, 2),
			floatingIPs: []resource.FloatingIP{
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-1"},
				{Provider: resource.ProviderNameMock, MockID: 2, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-2"},
				{Provider: resource.ProviderNameMock, MockID: 3, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-3"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{
					{ServerID: "2", FloatingIPID: "2"},
				},
			},
		},
		{
			name: "prefer_own_location",
			servers: append(
				servers(resource.StatusHealthy, "nbg1", "eu-central", 1, 2),
				servers(resource.StatusHealthy, "fsn1", "eu-central", 3, 4)...,
			),
			floatingIPs: []resource.FloatingIP{ // Start unassigned.
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-1"},
				{Provider: resource.ProviderNameMock, MockID: 2, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-2"},
				{Provider: resource.ProviderNameMock, MockID: 3, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-3"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{
					{ServerID: "1", FloatingIPID: "1"},
					{ServerID: "2", FloatingIPID: "2"},
					{ServerID: "1", FloatingIPID: "3"},
				},
			},
		},
		{
			name:    "other_location", // all IPs have index 0, so 1 and 2 share a home, 3 is an extra index 0 IP
			servers: servers(resource.StatusHealthy, "nbg1", "eu-central", 1, 2),
			floatingIPs: []resource.FloatingIP{
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-1"},
				{Provider: resource.ProviderNameMock, MockID: 2, Location: "fsn1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-2"},
				{Provider: resource.ProviderNameMock, MockID: 3, Location: "fsn1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-3"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{
					{ServerID: "1", FloatingIPID: "1"},
					{ServerID: "1", FloatingIPID: "2"},
					{ServerID: "2", FloatingIPID: "3"},
				},
			},
		},
		{
			name:    "different_network_zone",
			servers: servers(resource.StatusHealthy, "nbg1", "eu-north", 1),
			floatingIPs: []resource.FloatingIP{
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-1"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{},
			},
		},
		{
			name: "unhealthy_across_regions",
			servers: append(
				servers(resource.StatusUnhealthy, "nbg1", "eu-central", 1, 2),
				servers(resource.StatusHealthy, "fsn1", "eu-central", 3, 4)...,
			),
			floatingIPs: []resource.FloatingIP{
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1", FloatingIPName: "floating-ip-1"},
				{Provider: resource.ProviderNameMock, MockID: 2, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "2", FloatingIPName: "floating-ip-2"},
				{Provider: resource.ProviderNameMock, MockID: 3, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "", FloatingIPName: "floating-ip-3"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{
					{ServerID: "3", FloatingIPID: "1"},
					{ServerID: "4", FloatingIPID: "2"},
					{ServerID: "3", FloatingIPID: "3"},
				},
			},
		},
		{
			name: "no_index_on_ip_or_server", // a missing index (-1) does not match another missing index
			servers: append(
				unindexed(servers(resource.StatusHealthy, "nbg1", "eu-central", 1)),
				unindexed(servers(resource.StatusHealthy, "nbg1", "eu-central", 2))...,
			),
			floatingIPs: []resource.FloatingIP{
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", ResourceIndex: -1, CurrentTarget: "1"},
				{Provider: resource.ProviderNameMock, MockID: 2, Location: "nbg1", NetworkZone: "eu-central", ResourceIndex: -1, CurrentTarget: "1"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{
					{ServerID: "2", FloatingIPID: "2"},
				},
			},
		},
		{
			name:    "assigned_to_unknown_server",
			servers: servers(resource.StatusHealthy, "nbg1", "eu-central", 1),
			floatingIPs: []resource.FloatingIP{
				{Provider: resource.ProviderNameMock, MockID: 1, Location: "nbg1", NetworkZone: "eu-central", CurrentTarget: "1234", FloatingIPName: "floating-ip-1"},
			},
			expectedPlan: Plan{
				Actions: []ReassignFloatingIPAction{},
			},
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			state := NewState(tc.floatingIPs, tc.servers)

			plan := New(state)
			// The plan ID is random, so we can't compare it.
			plan.ID = uuid.UUID{}
			assert.Equal(t, tc.expectedPlan, plan)
		})
	}
}

// flipPair returns a floating IP pair with the given resource index: IPv4 with ID 10+index, IPv6 with ID 20+index.
// The target is the server ID both point at, or "" if unassigned.
func flipPair(location, networkZone string, index int, target string) []resource.FloatingIP {
	flip := func(id int64, ip netip.Addr) resource.FloatingIP {
		return resource.FloatingIP{
			Provider: resource.ProviderNameMock, MockID: id, FloatingIPName: fmt.Sprintf("floating-ip-%d", id),
			Location: location, NetworkZone: networkZone, ResourceIndex: index, IP: ip, CurrentTarget: target,
		}
	}
	return []resource.FloatingIP{flip(int64(10+index), v4), flip(int64(20+index), v6)}
}

// flipPairs returns pairs 0 to len(targets)-1, pair i pointing at targets[i].
func flipPairs(location, networkZone string, targets ...string) []resource.FloatingIP {
	var flips []resource.FloatingIP
	for i, target := range targets {
		flips = append(flips, flipPair(location, networkZone, i, target)...)
	}
	return flips
}

// moves returns actions moving both IPs of each pair, given as pair index to server ID.
func moves(pairs ...[2]int) Plan {
	actions := []ReassignFloatingIPAction{}
	for _, family := range []int{10, 20} {
		for _, p := range pairs {
			actions = append(actions, ReassignFloatingIPAction{
				FloatingIPID: fmt.Sprint(family + p[0]), ServerID: fmt.Sprint(p[1]),
			})
		}
	}
	return Plan{Actions: actions}
}

// zoneServers returns n servers in a location of network zone fr-par, with IDs firstID to firstID+n-1 and resource
// indexes 0 to n-1, like the servers of one zone of a Scaleway region.
func zoneServers(state resource.Status, location string, firstID int64, n int) []*resource.WithStatus[resource.Server] {
	servs := make([]*resource.WithStatus[resource.Server], n)
	for i := range n {
		serv := resource.Server{
			ServerName: fmt.Sprintf("mock-server-%d", firstID+int64(i)), MockID: firstID + int64(i),
			Location: location, NetworkZone: "fr-par", Provider: resource.ProviderNameMock, ResourceIndex: i,
		}
		servs[i] = resource.NewWithStatus(serv, resource.State{Status: state})
	}
	return servs
}

// unhealthy returns the servers with an unhealthy status.
func unhealthy(servs []*resource.WithStatus[resource.Server]) []*resource.WithStatus[resource.Server] {
	for i, s := range servs {
		servs[i] = resource.NewWithStatus(s.Resource, resource.State{Status: resource.StatusUnhealthy})
	}
	return servs
}

// excludedPar11 returns servers par1-0..2 (IDs 100-102) and par2-0..2 (IDs 200-202) without par1-1, as if it had
// an exclude tag such as flipper_disable.
func excludedPar11() []*resource.WithStatus[resource.Server] {
	par1 := zoneServers(resource.StatusHealthy, "fr-par-1", 100, 3)
	return slices.Concat(par1[:1], par1[2:], zoneServers(resource.StatusHealthy, "fr-par-2", 200, 3))
}

func TestPlanPairs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		servers      []*resource.WithStatus[resource.Server]
		floatingIPs  []resource.FloatingIP
		expectedPlan Plan
	}{
		{
			name: "regional", // IP location is the region, servers are in zones
			servers: slices.Concat(
				servers(resource.StatusHealthy, "fr-par-1", "fr-par", 0),
				servers(resource.StatusHealthy, "fr-par-3", "fr-par", 1),
			),
			floatingIPs:  flipPairs("fr-par", "fr-par", "", ""),
			expectedPlan: moves([2]int{0, 0}, [2]int{1, 1}),
		},
		{
			name: "regional_zones", // pairs fill zone 1, then zone 2: pairs 3 and 4 were on par2-1 and par1-2
			servers: slices.Concat(
				zoneServers(resource.StatusHealthy, "fr-par-1", 100, 3),
				zoneServers(resource.StatusHealthy, "fr-par-2", 200, 3),
			),
			floatingIPs:  flipPairs("fr-par", "fr-par", "100", "101", "102", "201", "102", "202"),
			expectedPlan: moves([2]int{3, 200}, [2]int{4, 201}),
		},
		{
			name: "regional_zones_fewer_pairs", // both pairs in zone 1
			servers: slices.Concat(
				zoneServers(resource.StatusHealthy, "fr-par-1", 100, 2),
				zoneServers(resource.StatusHealthy, "fr-par-2", 200, 2),
			),
			floatingIPs:  flipPairs("fr-par", "fr-par", "", ""),
			expectedPlan: moves([2]int{0, 100}, [2]int{1, 101}),
		},
		{
			name: "regional_three_zones", // zone 3 has no pairs
			servers: slices.Concat(
				zoneServers(resource.StatusHealthy, "fr-par-1", 100, 3),
				zoneServers(resource.StatusHealthy, "fr-par-2", 200, 3),
				zoneServers(resource.StatusHealthy, "fr-par-3", 300, 3),
			),
			floatingIPs: flipPairs("fr-par", "fr-par", "", "", "", "", "", ""),
			expectedPlan: moves(
				[2]int{0, 100}, [2]int{1, 101}, [2]int{2, 102}, [2]int{3, 200}, [2]int{4, 201}, [2]int{5, 202},
			),
		},
		{
			name: "regional_zones_server_down", // only pair 1 moves, to the first server with the fewest pairs
			servers: slices.Concat(
				zoneServers(resource.StatusHealthy, "fr-par-1", 100, 3)[0:1],
				unhealthy(zoneServers(resource.StatusHealthy, "fr-par-1", 100, 3)[1:2]),
				zoneServers(resource.StatusHealthy, "fr-par-1", 100, 3)[2:],
				zoneServers(resource.StatusHealthy, "fr-par-2", 200, 3),
			),
			floatingIPs:  flipPairs("fr-par", "fr-par", "100", "101", "102", "200", "201", "202"),
			expectedPlan: moves([2]int{1, 100}),
		},
		{
			// par1-1 is excluded, so not in the state: flipper leaves the IPs on it, and the other pairs stay.
			name:         "regional_zones_server_excluded",
			servers:      excludedPar11(),
			floatingIPs:  flipPairs("fr-par", "fr-par", "100", "101", "102", "200", "201", "202"),
			expectedPlan: moves(),
		},
		{
			// With par1-1 excluded, its pair goes to the first server with the fewest pairs, and the other pairs stay.
			name:         "regional_zones_server_excluded_unassigned",
			servers:      excludedPar11(),
			floatingIPs:  flipPairs("fr-par", "fr-par", "100", "", "102", "200", "201", "202"),
			expectedPlan: moves([2]int{1, 100}),
		},
		{
			name:        "more_pairs_than_servers",
			servers:     servers(resource.StatusHealthy, "nbg1", "eu-central", 0, 1, 2, 3),
			floatingIPs: flipPairs("nbg1", "eu-central", "", "", "", "", "", ""),
			expectedPlan: moves(
				[2]int{0, 0}, [2]int{1, 1}, [2]int{2, 2}, [2]int{3, 3}, [2]int{4, 0}, [2]int{5, 1},
			),
		},
		{
			name: "server_down", // only the pairs on server 1 move, to different servers
			servers: slices.Concat(
				servers(resource.StatusHealthy, "nbg1", "eu-central", 0, 2, 3),
				servers(resource.StatusUnhealthy, "nbg1", "eu-central", 1),
			),
			floatingIPs:  flipPairs("nbg1", "eu-central", "0", "1", "2", "3", "0", "1"),
			expectedPlan: moves([2]int{1, 2}, [2]int{5, 3}),
		},
		{
			name:         "server_recovered", // the pairs move back home
			servers:      servers(resource.StatusHealthy, "nbg1", "eu-central", 0, 1, 2, 3),
			floatingIPs:  flipPairs("nbg1", "eu-central", "0", "2", "2", "3", "0", "3"),
			expectedPlan: moves([2]int{1, 1}, [2]int{5, 1}),
		},
		{
			name:    "exact_index_match", // one server per pair, indexes start at 1
			servers: servers(resource.StatusHealthy, "fsn1", "eu-central", 1, 2, 3),
			floatingIPs: slices.Concat(
				flipPair("fsn1", "eu-central", 1, ""),
				flipPair("fsn1", "eu-central", 2, ""),
				flipPair("fsn1", "eu-central", 3, ""),
			),
			expectedPlan: moves([2]int{1, 1}, [2]int{2, 2}, [2]int{3, 3}),
		},
		{
			name:         "in_place",
			servers:      servers(resource.StatusHealthy, "nbg1", "eu-central", 0, 1),
			floatingIPs:  flipPairs("nbg1", "eu-central", "0", "1", "0"),
			expectedPlan: moves(),
		},
		{
			name:    "ipv4_only",
			servers: servers(resource.StatusHealthy, "nbg1", "eu-central", 0, 1),
			floatingIPs: slices.Concat(
				flipPair("nbg1", "eu-central", 0, "0"),
				flipPair("nbg1", "eu-central", 1, "")[:1],
			),
			expectedPlan: Plan{Actions: []ReassignFloatingIPAction{{FloatingIPID: "11", ServerID: "1"}}},
		},
		{
			name:    "partner_split", // the IPv6 joins its partner
			servers: servers(resource.StatusHealthy, "nbg1", "eu-central", 0, 1),
			floatingIPs: []resource.FloatingIP{
				flipPair("nbg1", "eu-central", 0, "0")[0],
				flipPair("nbg1", "eu-central", 0, "1")[1],
			},
			expectedPlan: Plan{Actions: []ReassignFloatingIPAction{{FloatingIPID: "20", ServerID: "0"}}},
		},
		{
			name: "unindexed_server_not_home",
			servers: slices.Concat(
				servers(resource.StatusHealthy, "nbg1", "eu-central", 0, 1),
				unindexed(servers(resource.StatusHealthy, "nbg1", "eu-central", 9)),
			),
			floatingIPs:  flipPairs("nbg1", "eu-central", "", "", ""),
			expectedPlan: moves([2]int{0, 0}, [2]int{1, 1}, [2]int{2, 0}),
		},
		{
			name: "unindexed_server_fallback",
			servers: slices.Concat(
				servers(resource.StatusUnhealthy, "nbg1", "eu-central", 0),
				servers(resource.StatusHealthy, "nbg1", "eu-central", 1),
				unindexed(servers(resource.StatusHealthy, "nbg1", "eu-central", 9)),
			),
			floatingIPs:  flipPairs("nbg1", "eu-central", "0", "1", "0"),
			expectedPlan: moves([2]int{0, 9}, [2]int{2, 1}),
		},
		{
			name:         "no_healthy_servers", // all servers are candidates
			servers:      servers(resource.StatusUnhealthy, "nbg1", "eu-central", 0, 1),
			floatingIPs:  flipPairs("nbg1", "eu-central", "", ""),
			expectedPlan: moves([2]int{0, 0}, [2]int{1, 1}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			plan := New(NewState(tc.floatingIPs, tc.servers))
			plan.ID = uuid.UUID{}
			assert.Equal(t, tc.expectedPlan, plan)
		})
	}
}

func TestStateCloneHasItsOwnMaps(t *testing.T) {
	t.Parallel()
	server := resource.NewWithStatus(resource.Server{Provider: resource.ProviderNameMock, MockID: 1},
		resource.State{Status: resource.StatusHealthy})
	fip := resource.FloatingIP{Provider: resource.ProviderNameMock, MockID: 100}
	s := NewState([]resource.FloatingIP{fip}, []*resource.WithStatus[resource.Server]{server})

	clone := s.Clone()
	delete(s.FloatingIPs, fip.ID())
	delete(s.Servers, server.Resource.ID())

	assert.Len(t, clone.FloatingIPs, 1)
	assert.Len(t, clone.Servers, 1)
}
