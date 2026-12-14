package hetzner

import (
	"net/netip"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// getTargetIPv6Address returns the target IPv6 address for a given IPv6 network, which is the second address in the
// network range. This is necessary in Hetzner,
// see https://docs.hetzner.com/cloud/servers/getting-started/connecting-to-the-server/
func getTargetIPv6Address(netIPv6 hcloud.ServerPublicNetIPv6) netip.Addr {
	if netIPv6.IsUnspecified() {
		return netip.Addr{}
	}
	if netIPv6.Network == nil {
		// No network to pick an address from: use the address itself.
		addr, _ := netip.AddrFromSlice(netIPv6.IP)
		return addr
	}
	// Prefix is something like "2a01:4f8:1c17:1d1::/64"
	prefix, err := netip.ParsePrefix(netIPv6.Network.String())
	if err != nil {
		return netip.Addr{}
	}

	if prefix.IsSingleIP() {
		return prefix.Addr()
	}
	// Will return "2a01:4f8:1c17:1d1::1"
	return prefix.Addr().Next()
}

// getTargetIPv4Address returns the public IPv4 address of a server, or the zero address if it has none: servers
// can be created without a public IPv4 address.
func getTargetIPv4Address(netIPv4 hcloud.ServerPublicNetIPv4) netip.Addr {
	if netIPv4.IsUnspecified() {
		return netip.Addr{}
	}
	addr, ok := netip.AddrFromSlice(netIPv4.IP)
	if !ok {
		return netip.Addr{}
	}
	return addr.Unmap()
}
