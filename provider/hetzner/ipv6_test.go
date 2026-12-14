package hetzner

import (
	"net"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/stretchr/testify/require"
)

func TestGetIPv6AddressFromNetwork(t *testing.T) {
	ip, net, err := net.ParseCIDR("2a01:4f8:1c17:1d1::/64")
	require.NoError(t, err)

	publicNet := hcloud.ServerPublicNetIPv6{
		ID:      0,
		Network: net,
		IP:      ip,
		Blocked: false,
	}

	addr := getTargetIPv6Address(publicNet)
	require.Equal(t, "2a01:4f8:1c17:1d1::1", addr.String())
}

func TestServersWithoutAddresses(t *testing.T) {
	// A server without a public IPv4 or IPv6 address has the zero address, instead of panicking.
	require.False(t, getTargetIPv4Address(hcloud.ServerPublicNetIPv4{}).IsValid())
	require.False(t, getTargetIPv6Address(hcloud.ServerPublicNetIPv6{}).IsValid())

	require.Equal(t, "203.0.113.7", getTargetIPv4Address(hcloud.ServerPublicNetIPv4{IP: net.ParseIP("203.0.113.7")}).String())
	// An IPv6 address without its network.
	require.Equal(t, "2a01:4f8::1", getTargetIPv6Address(hcloud.ServerPublicNetIPv6{IP: net.ParseIP("2a01:4f8::1")}).String())
}
