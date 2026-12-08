package scaleway

import (
	"net"
	"testing"

	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	"github.com/stretchr/testify/assert"
)

func TestTargetIPv6Address(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		address  string
		netmask  string
		mac      string
		expected string
	}{
		{
			name:     "slaac_prefix",
			address:  "2001:bc8:711:baa6::",
			netmask:  "64",
			mac:      "de:00:00:12:34:56",
			expected: "2001:bc8:711:baa6:dc00:ff:fe12:3456",
		},
		{
			name:     "host_address",
			address:  "2001:bc8:711:baa6::1",
			netmask:  "64",
			mac:      "de:00:00:12:34:56",
			expected: "2001:bc8:711:baa6::1",
		},
		{
			name:     "single_address",
			address:  "2001:bc8:711:baa6::",
			netmask:  "128",
			mac:      "de:00:00:12:34:56",
			expected: "2001:bc8:711:baa6::",
		},
		{
			name:     "not_slash_64",
			address:  "2001:bc8:711:ba00::",
			netmask:  "56",
			mac:      "de:00:00:12:34:56",
			expected: "",
		},
		{
			name:     "invalid_mac",
			address:  "2001:bc8:711:baa6::",
			netmask:  "64",
			mac:      "",
			expected: "",
		},
		{
			name:     "not_ipv6",
			address:  "51.15.0.1",
			netmask:  "32",
			mac:      "de:00:00:12:34:56",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ip := &instance.ServerIP{
				Address: net.ParseIP(tt.address),
				Netmask: tt.netmask,
				Family:  instance.ServerIPIPFamilyInet6,
			}
			addr, err := targetIPv6Address(ip, tt.mac)
			if tt.expected == "" {
				assert.Error(t, err)
				assert.False(t, addr.IsValid())
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.expected, addr.String())
		})
	}
}
