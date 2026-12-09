package scaleway

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"

	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
)

// addrFromIP converts a net.IP to a netip.Addr, returning the zero value if it is invalid.
func addrFromIP(ip net.IP) netip.Addr {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}
	}
	return addr.Unmap()
}

// targetIPv6Address returns the address to health check a server on for one of its IPv6 public IPs.
//
// A routed IPv6 is a /64 prefix that the server configures with SLAAC, so the API returns the prefix and not the
// server's address. In that case the address is the prefix plus the EUI-64 interface ID of the server's MAC address.
func targetIPv6Address(ip *instance.ServerIP, macAddress string) (netip.Addr, error) {
	addr := addrFromIP(ip.Address)
	if !addr.Is6() {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv6 address", ip.Address)
	}

	bits, err := strconv.Atoi(ip.Netmask)
	if err != nil || bits >= 128 {
		return addr, nil
	}

	prefix := netip.PrefixFrom(addr, bits).Masked()
	if prefix.Addr() != addr { // Already a host address.
		return addr, nil
	}
	if bits != 64 {
		return netip.Addr{}, fmt.Errorf("can not derive an address in %s, only /64 is supported", prefix)
	}

	iid, ok := eui64InterfaceID(macAddress)
	if !ok {
		return netip.Addr{}, fmt.Errorf("can not derive an address in %s from MAC address %q", prefix, macAddress)
	}

	b := addr.As16()
	copy(b[8:], iid[:])
	return netip.AddrFrom16(b), nil
}

// eui64InterfaceID returns the modified EUI-64 interface ID for a MAC address (RFC 4291 appendix A).
func eui64InterfaceID(macAddress string) ([8]byte, bool) {
	mac, err := net.ParseMAC(macAddress)
	if err != nil || len(mac) != 6 {
		return [8]byte{}, false
	}
	return [8]byte{mac[0] ^ 0x02, mac[1], mac[2], 0xff, 0xfe, mac[3], mac[4], mac[5]}, true
}
