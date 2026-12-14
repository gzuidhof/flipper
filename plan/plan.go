package plan

import (
	"cmp"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/gzuidhof/flipper/resource"
)

// ReassignFloatingIPAction is a plan to reassign a floating IP to a different server.
type ReassignFloatingIPAction struct {
	// FloatingIPID is the ID of the floating IP to be reassigned.
	FloatingIPID string

	// ServerID string is the ID of the server to which the floating IP should be reassigned.
	ServerID string
}

// String returns a string representation of the action.
func (a ReassignFloatingIPAction) String() string {
	return a.FloatingIPID + " -> " + a.ServerID
}

// Plan describes the changeset to be applied to the cloud resources.
type Plan struct {
	// ID is a random UUID to identify the plan.
	ID      uuid.UUID
	Actions []ReassignFloatingIPAction
}

// AddAction adds an action to the plan.
func (p *Plan) AddAction(action ReassignFloatingIPAction) {
	p.Actions = append(p.Actions, action)
}

// pair is up to one IPv4 and one IPv6 floating IP with the same location, network zone and resource index.
// A pair is planned as one, so both IPs always end up on the same server.
type pair struct {
	location    string
	networkZone string
	index       int
	// ordinal is 0 for the first pair with this location and index, higher for extra pairs with the same index.
	// Only the first pair has a home server.
	ordinal int
	flips   []resource.FloatingIP
}

// New takes the current state of the cloud resources and returns a plan for reassigning floating IPs.
//
// Floating IPs are planned in pairs of one IPv4 and one IPv6 with the same resource index. Pair i's home is the
// server with resource index i, else the (i % N)th indexed server, where N counts all indexed servers the pair can
// use, healthy or not. Pairs whose servers are in several locations with the same indexes fill them a location at a
// time instead (see homeServerInGrid). A pair whose home is unhealthy goes to the healthy server with the fewest pairs.
func New(s State) Plan {
	candidates := sortServers(s.CandidateServers())
	// All servers, healthy or not: a failing server must not change the home of pairs on other servers.
	allServers := sortServers(slices.Collect(maps.Values(s.Servers)))

	isCandidate := map[string]bool{}
	// Network zones that contain at least one candidate server.
	availableRegions := map[string]bool{}
	for _, server := range candidates {
		isCandidate[server.Resource.ID()] = true
		availableRegions[server.Resource.NetworkZone] = true
	}

	var todo []resource.FloatingIP
	for _, flip := range s.CandidateFloatingIPs() {
		if !availableRegions[flip.NetworkZone] {
			slog.Warn("no candidate servers in network zone for floating IP",
				slog.String("network_zone", flip.NetworkZone),
				slog.String("floating_ip_id", flip.ID()),
			)
			continue
		}
		todo = append(todo, flip)
	}

	// Floating IP ID to server ID
	proposal := map[string]string{}
	// Server ID to number of pairs assigned to it
	pairCount := map[string]int{}
	assign := func(p pair, serverID string) {
		for _, flip := range p.flips {
			proposal[flip.ID()] = serverID
		}
		pairCount[serverID]++
	}

	// First every pair goes to its home server, if it is a candidate.
	var homeless []pair
	for _, p := range makePairs(todo) {
		if home := homeServer(p, allServers); home != nil && isCandidate[home.Resource.ID()] {
			assign(p, home.Resource.ID())
			continue
		}
		homeless = append(homeless, p)
	}

	// Then the other pairs go to the candidate with the fewest pairs, in order of resource index and name.
	for _, p := range homeless {
		var minServerID string
		minCount := 0
		for _, server := range eligibleServers(p, candidates) {
			if count := pairCount[server.Resource.ID()]; minServerID == "" || count < minCount {
				minCount, minServerID = count, server.Resource.ID()
			}
		}
		assign(p, minServerID)
	}

	// Now we remove any assignments that are already in place.
	for _, flip := range s.FloatingIPs {
		if flip.CurrentTarget == "" {
			continue
		}
		if flip.CurrentTarget == proposal[flip.ID()] {
			delete(proposal, flip.ID())
		}
	}

	return planFromProposal(proposal)
}

// makePairs groups floating IPs (sorted by ID) into pairs of one IPv4 and one IPv6 with the same location,
// network zone and resource index. IPs without a resource index each form their own pair.
func makePairs(flips []resource.FloatingIP) []pair {
	type key struct {
		location, networkZone string
		index                 int
	}
	type families struct{ v4, v6 []resource.FloatingIP }
	groups := map[key]*families{}
	var pairs []pair

	for _, flip := range flips {
		if flip.ResourceIndex < 0 {
			pairs = append(pairs, pair{
				location: flip.Location, networkZone: flip.NetworkZone, index: -1, flips: []resource.FloatingIP{flip},
			})
			continue
		}
		k := key{flip.Location, flip.NetworkZone, flip.ResourceIndex}
		if groups[k] == nil {
			groups[k] = &families{}
		}
		if flip.IP.Is6() {
			groups[k].v6 = append(groups[k].v6, flip)
		} else {
			groups[k].v4 = append(groups[k].v4, flip)
		}
	}

	for k, g := range groups {
		for i := range max(len(g.v4), len(g.v6)) {
			p := pair{location: k.location, networkZone: k.networkZone, index: k.index, ordinal: i}
			if i < len(g.v4) {
				p.flips = append(p.flips, g.v4[i])
			}
			if i < len(g.v6) {
				p.flips = append(p.flips, g.v6[i])
			}
			pairs = append(pairs, p)
		}
	}

	// Sort to make the plan deterministic, pairs without an index last.
	slices.SortFunc(pairs, func(a, b pair) int {
		return cmp.Or(
			cmp.Compare(uint(a.index), uint(b.index)), // -1 becomes the largest
			cmp.Compare(a.ordinal, b.ordinal),
			cmp.Compare(a.location, b.location),
			cmp.Compare(a.networkZone, b.networkZone),
			cmp.Compare(a.flips[0].ID(), b.flips[0].ID()),
		)
	})
	return pairs
}

// homeServer returns the server a pair prefers, or nil if it has none: the server with the pair's resource index,
// else the (index % N)th of the N indexed servers the pair can use. If those servers are in several locations that
// each number their servers from the same indexes, see homeServerInGrid.
func homeServer(p pair, servers []*resource.WithStatus[resource.Server]) *resource.WithStatus[resource.Server] {
	if p.index < 0 || p.ordinal > 0 {
		return nil
	}

	eligible := eligibleServers(p, servers)
	if g, ok := gridOf(eligible); ok {
		return homeServerInGrid(p, eligible, g)
	}

	var indexed []*resource.WithStatus[resource.Server]
	for _, server := range eligible {
		if server.Resource.ResourceIndex == p.index {
			return server
		}
		if server.Resource.ResourceIndex >= 0 {
			indexed = append(indexed, server)
		}
	}
	if len(indexed) == 0 {
		return nil
	}
	return indexed[p.index%len(indexed)]
}

// grid holds the sorted locations and resource indexes of servers in several locations that repeat indexes.
type grid struct {
	locations []string
	indexes   []int
}

// gridOf returns the grid of the indexed servers, if they are in more than one location and some resource index
// is used in more than one of them, such as the zones of a Scaleway region that each have servers 0 to 2.
func gridOf(servers []*resource.WithStatus[resource.Server]) (grid, bool) {
	var g grid
	n := 0
	for _, server := range servers {
		if server.Resource.ResourceIndex >= 0 {
			g.locations = append(g.locations, server.Resource.Location)
			g.indexes = append(g.indexes, server.Resource.ResourceIndex)
			n++
		}
	}
	slices.Sort(g.locations)
	slices.Sort(g.indexes)
	g.locations, g.indexes = slices.Compact(g.locations), slices.Compact(g.indexes)
	return g, len(g.locations) > 1 && len(g.indexes) < n
}

// homeServerInGrid returns the home of a pair whose servers form a grid of locations by resource index. The pairs
// fill it a location at a time: with K resource indexes in L locations, pair i goes to the (i % K)th index in the
// ((i / K) % L)th location. When every location has every index, that is the (i % N)th server sorted by location,
// resource index and name. A missing server leaves its pairs without a home, rather than moving the pairs of the
// servers after it.
func homeServerInGrid(p pair, servers []*resource.WithStatus[resource.Server], g grid) *resource.WithStatus[resource.Server] {
	location := g.locations[p.index/len(g.indexes)%len(g.locations)]
	index := g.indexes[p.index%len(g.indexes)]
	for _, server := range servers { // sorted by resource index, name and ID
		if server.Resource.Location == location && server.Resource.ResourceIndex == index {
			return server
		}
	}
	return nil
}

// eligibleServers returns the servers in the pair's location, or in its network zone if none are in its location.
func eligibleServers(p pair, servers []*resource.WithStatus[resource.Server]) []*resource.WithStatus[resource.Server] {
	var inLocation, inNetworkZone []*resource.WithStatus[resource.Server]
	for _, server := range servers {
		if server.Resource.Location == p.location {
			inLocation = append(inLocation, server)
		}
		if server.Resource.NetworkZone == p.networkZone {
			inNetworkZone = append(inNetworkZone, server)
		}
	}
	if len(inLocation) > 0 {
		return inLocation
	}
	return inNetworkZone
}

// sortServers sorts servers by resource index (servers without one last), then name and ID.
func sortServers(servers []*resource.WithStatus[resource.Server]) []*resource.WithStatus[resource.Server] {
	slices.SortFunc(servers, func(a, b *resource.WithStatus[resource.Server]) int {
		return cmp.Or(
			cmp.Compare(uint(a.Resource.ResourceIndex), uint(b.Resource.ResourceIndex)), // -1 becomes the largest
			cmp.Compare(a.Resource.Name(), b.Resource.Name()),
			cmp.Compare(a.Resource.ID(), b.Resource.ID()),
		)
	})
	return servers
}

// planFromProposal creates a plan from a proposal.
// The proposal is a map of floating IP IDs to server IDs.
func planFromProposal(proposal map[string]string) Plan {
	plan := Plan{
		ID:      uuid.New(),
		Actions: make([]ReassignFloatingIPAction, 0, len(proposal)),
	}

	// Let's order by floating IP ID to make the plan deterministic.
	proposalKeys := make([]string, 0, len(proposal))
	for flipID := range proposal {
		proposalKeys = append(proposalKeys, flipID)
	}
	slices.Sort(proposalKeys)

	for _, k := range proposalKeys {
		plan.AddAction(ReassignFloatingIPAction{
			ServerID:     proposal[k],
			FloatingIPID: k,
		})
	}

	return plan
}

// String returns a string representation of the plan.
func (p Plan) String() string {
	actionStrings := make([]string, 0, len(p.Actions))
	for _, action := range p.Actions {
		actionStrings = append(actionStrings, action.String())
	}
	res := "Plan{"
	if len(actionStrings) > 0 {
		res += " " + strings.Join(actionStrings, ", ") + " "
	}
	res += "}"
	return res
}

// Empty returns true if the plan is empty.
func (p Plan) Empty() bool {
	return len(p.Actions) == 0
}

// ToBeReassignedMap returns the floating IP IDs that will be reassigned.
func (p Plan) ToBeReassignedMap() map[string]bool {
	m := make(map[string]bool, len(p.Actions))
	for _, action := range p.Actions {
		m[action.FloatingIPID] = true
	}
	return m
}
