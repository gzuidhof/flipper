package scaleway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/resource"
	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	instancev2 "github.com/scaleway/scaleway-sdk-go/api/instance/v2alpha1"
	"github.com/scaleway/scaleway-sdk-go/api/ipam/v1"
	"github.com/scaleway/scaleway-sdk-go/scw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeAPI struct {
	ips     []*ipam.IP
	servers []*instance.Server

	ipRequests       []*ipam.ListIPsRequest
	serverRequests   []*instance.ListServersRequest
	serverV2Requests []*instancev2.ListServersRequest
	attaches         []*instancev2.AttachServerIPRequest

	listErr   error
	listV2Err error
	// attachErrs are returned by successive AttachServerIP calls, nil once exhausted.
	attachErrs []error
}

func (f *fakeAPI) ListIPs(req *ipam.ListIPsRequest, _ ...scw.RequestOption) (*ipam.ListIPsResponse, error) {
	f.ipRequests = append(f.ipRequests, req)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &ipam.ListIPsResponse{IPs: f.ips}, nil
}

func (f *fakeAPI) ListServers(
	req *instance.ListServersRequest, _ ...scw.RequestOption,
) (*instance.ListServersResponse, error) {
	f.serverRequests = append(f.serverRequests, req)
	if f.listErr != nil {
		return nil, f.listErr
	}
	var servers []*instance.Server
	for _, srv := range f.servers {
		if srv.Zone == req.Zone {
			servers = append(servers, srv)
		}
	}
	return &instance.ListServersResponse{Servers: servers}, nil
}

func (f *fakeAPI) ListServersV2(
	req *instancev2.ListServersRequest, _ ...scw.RequestOption,
) (*instancev2.ListServersResponse, error) {
	f.serverV2Requests = append(f.serverV2Requests, req)
	if f.listV2Err != nil {
		return nil, f.listV2Err
	}
	return &instancev2.ListServersResponse{}, nil
}

func (f *fakeAPI) AttachServerIP(
	req *instancev2.AttachServerIPRequest, _ ...scw.RequestOption,
) (*instancev2.Server, error) {
	f.attaches = append(f.attaches, req)
	if len(f.attachErrs) > 0 {
		err := f.attachErrs[0]
		f.attachErrs = f.attachErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	return &instancev2.Server{}, nil
}

const projectID = "11111111-1111-1111-1111-111111111111"

func testConfig() cfgmodel.GroupConfig {
	return cfgmodel.GroupConfig{
		ID:          "test",
		DisplayName: "Test",
		Provider:    "scaleway",
		Scaleway: &cfgmodel.ScalewayProviderConfig{
			ProjectID: projectID,
			Zones:     []string{"fr-par-1"},
			FloatingIPs: cfgmodel.ScalewaySelector{
				Tags:        []string{"role=lb-floating-ip"},
				ExcludeTags: []string{"flipper_disable"},
			},
			Servers: cfgmodel.ScalewaySelector{
				Tags:        []string{"role=lb"},
				ExcludeTags: []string{"flipper_disable"},
			},
		},
	}
}

func ipNet(t *testing.T, cidr string) scw.IPNet {
	t.Helper()
	ip, n, err := net.ParseCIDR(cidr)
	require.NoError(t, err)
	n.IP = ip
	return scw.IPNet{IPNet: *n}
}

func testAPI(t *testing.T) *fakeAPI {
	t.Helper()

	// Attached to srv-0, so its location is the zone of srv-0.
	attached := &ipam.IP{
		ID:       "ip-v4",
		Address:  ipNet(t, "51.15.0.10/32"),
		Tags:     []string{"role=lb-floating-ip", "resource_index=0", "name=flip-v4-0"},
		Resource: &ipam.Resource{Type: ipam.ResourceTypeInstanceServer, ID: "srv-0"},
	}
	// The zone tag sets its location.
	withZone := &ipam.IP{
		ID:      "ip-v6",
		Address: ipNet(t, "2001:db8:1::/64"),
		IsIPv6:  true,
		Tags:    []string{"role=lb-floating-ip", "zone=fr-par-3"},
	}
	// Unattached and no zone tag, so its location is the region.
	unattached := &ipam.IP{
		ID:      "ip-free",
		Address: ipNet(t, "51.15.0.13/32"),
		Tags:    []string{"role=lb-floating-ip"},
	}
	disabled := &ipam.IP{
		ID:      "ip-disabled",
		Address: ipNet(t, "51.15.0.11/32"),
		Tags:    []string{"role=lb-floating-ip", "flipper_disable"},
	}
	noAddress := &ipam.IP{
		ID:   "ip-no-address",
		Tags: []string{"role=lb-floating-ip"},
	}
	onLoadBalancer := &ipam.IP{
		ID:       "ip-lb",
		Address:  ipNet(t, "51.15.0.14/32"),
		Tags:     []string{"role=lb-floating-ip"},
		Resource: &ipam.Resource{Type: ipam.ResourceTypeLBServer, ID: "lb-1"},
	}
	// Not all selector tags, the API returns everything in the project.
	partial := &ipam.IP{
		ID:      "ip-other",
		Address: ipNet(t, "51.15.0.12/32"),
		Tags:    []string{"role=other"},
	}

	srv0 := &instance.Server{
		ID:         "srv-0",
		Name:       "lb-0",
		Zone:       scw.ZoneFrPar1,
		Tags:       []string{"role=lb", "resource_index=0"},
		MacAddress: "de:00:00:12:34:56",
		PublicIPs: []*instance.ServerIP{
			// The attached floating IP comes first, it must not be used as the server's own address.
			{
				ID: "ip-v4-instance", IpamID: "ip-v4", Address: net.ParseIP("51.15.0.10"), Netmask: "32",
				Family: instance.ServerIPIPFamilyInet,
			},
			{ID: "own-v4", Address: net.ParseIP("51.15.0.1"), Netmask: "32", Family: instance.ServerIPIPFamilyInet},
			{ID: "own-v6", Address: net.ParseIP("2001:db8:2::"), Netmask: "64", Family: instance.ServerIPIPFamilyInet6},
		},
	}
	srvDisabled := &instance.Server{
		ID:   "srv-disabled",
		Name: "lb-disabled",
		Zone: scw.ZoneFrPar1,
		Tags: []string{"role=lb", "flipper_disable"},
	}

	return &fakeAPI{
		ips:     []*ipam.IP{attached, withZone, unattached, disabled, noAddress, onLoadBalancer, partial},
		servers: []*instance.Server{srv0, srvDisabled},
	}
}

func TestPoll(t *testing.T) {
	t.Parallel()

	api := testAPI(t)
	p, err := newProvider(api, testConfig())
	require.NoError(t, err)

	group, err := p.Poll(context.Background())
	require.NoError(t, err)

	require.Len(t, api.ipRequests, 1)
	assert.Equal(t, scw.RegionFrPar, api.ipRequests[0].Region)
	assert.Equal(t, projectID, *api.ipRequests[0].ProjectID)
	assert.True(t, *api.ipRequests[0].Regional)
	assert.Empty(t, api.ipRequests[0].Tags)
	require.Len(t, api.serverRequests, 1)
	assert.Empty(t, api.serverRequests[0].Tags)

	assert.Equal(t, []resource.FloatingIP{
		{
			Provider:       resource.ProviderNameScaleway,
			ScalewayID:     "ip-v4",
			FloatingIPName: "flip-v4-0",
			Location:       "fr-par", // the region, not the zone of srv-0
			NetworkZone:    "fr-par",
			IP:             netip.MustParseAddr("51.15.0.10"),
			CurrentTarget:  "srv-0",
			ResourceIndex:  0,
			URL:            "https://console.scaleway.com/ipam/",
		},
		{
			Provider:       resource.ProviderNameScaleway,
			ScalewayID:     "ip-v6",
			FloatingIPName: "2001:db8:1::",
			Location:       "fr-par-3",
			NetworkZone:    "fr-par",
			IP:             netip.MustParseAddr("2001:db8:1::"),
			ResourceIndex:  -1,
			URL:            "https://console.scaleway.com/ipam/",
		},
		{
			Provider:       resource.ProviderNameScaleway,
			ScalewayID:     "ip-free",
			FloatingIPName: "51.15.0.13",
			Location:       "fr-par",
			NetworkZone:    "fr-par",
			IP:             netip.MustParseAddr("51.15.0.13"),
			ResourceIndex:  -1,
			URL:            "https://console.scaleway.com/ipam/",
		},
	}, group.FloatingIPs)

	assert.Equal(t, []resource.Server{
		{
			Provider:      resource.ProviderNameScaleway,
			ScalewayID:    "srv-0",
			ServerName:    "lb-0",
			Location:      "fr-par-1",
			NetworkZone:   "fr-par",
			ResourceIndex: 0,
			PublicIPv4:    netip.MustParseAddr("51.15.0.1"),
			PublicIPv6:    netip.MustParseAddr("2001:db8:2:0:dc00:ff:fe12:3456"),
			URL:           "https://console.scaleway.com/instance/servers/fr-par-1/srv-0/overview",
		},
	}, group.Servers)
}

func TestPollMultipleZones(t *testing.T) {
	t.Parallel()

	api := testAPI(t)
	api.servers = append(api.servers, &instance.Server{
		ID:   "srv-par2",
		Name: "lb-par2",
		Zone: scw.ZoneFrPar3,
		Tags: []string{"role=lb"},
	})

	cfg := testConfig()
	cfg.Scaleway.Zones = []string{"fr-par-1", "fr-par-3"}
	p, err := newProvider(api, cfg)
	require.NoError(t, err)

	group, err := p.Poll(context.Background())
	require.NoError(t, err)

	assert.Len(t, api.ipRequests, 1)
	assert.Len(t, api.serverRequests, 2)
	require.Len(t, group.Servers, 2)
	assert.Equal(t, "fr-par-3", group.Servers[1].Location)
	assert.Equal(t, "fr-par", group.Servers[1].NetworkZone)
}

func TestNewProviderZones(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.Scaleway.Zones = []string{"fr-par-1", "nl-ams-1"}
	_, err := newProvider(&fakeAPI{}, cfg)
	require.Error(t, err)

	cfg.Scaleway.Zones = []string{"paris"}
	_, err = newProvider(&fakeAPI{}, cfg)
	require.Error(t, err)
}

func TestPollError(t *testing.T) {
	t.Parallel()

	api := testAPI(t)
	api.listErr = errors.New("boom")
	p, err := newProvider(api, testConfig())
	require.NoError(t, err)

	_, err = p.Poll(context.Background())
	require.Error(t, err)
}

func TestCheckAccess(t *testing.T) {
	t.Parallel()

	api := &fakeAPI{}
	p, err := newProvider(api, testConfig())
	require.NoError(t, err)

	require.NoError(t, p.checkAccess(context.Background()))
	require.Len(t, api.ipRequests, 1)
	assert.Equal(t, uint32(1), *api.ipRequests[0].PageSize)
	assert.True(t, *api.ipRequests[0].Regional)
	require.Len(t, api.serverRequests, 1)
	require.Len(t, api.serverV2Requests, 1)
	assert.Equal(t, projectID, api.serverV2Requests[0].ProjectID)

	for _, err := range []error{
		&scw.PermissionsDeniedError{},
		&scw.DeniedAuthenticationError{},
		&scw.ResponseError{StatusCode: http.StatusUnauthorized},
	} {
		api.listErr = err
		require.ErrorIs(t, p.checkAccess(context.Background()), err)
	}

	// No access to the alpha API, e.g. when it is not enabled for the project.
	api.listErr = nil
	api.listV2Err = &scw.ResponseError{StatusCode: http.StatusForbidden}
	require.ErrorIs(t, p.checkAccess(context.Background()), api.listV2Err)
	api.listV2Err = nil

	// Outages and network errors don't stop flipper from starting.
	for _, err := range []error{
		&scw.ResponseError{StatusCode: http.StatusServiceUnavailable},
		&scw.ResponseError{StatusCode: http.StatusTooManyRequests},
		errors.New("connection refused"),
	} {
		api.listErr = err
		require.NoError(t, p.checkAccess(context.Background()))
	}
}

func TestAssignFloatingIP(t *testing.T) {
	t.Parallel()

	flip := resource.FloatingIP{Provider: resource.ProviderNameScaleway, ScalewayID: "ip-v4", NetworkZone: "fr-par"}
	srv := resource.Server{
		Provider: resource.ProviderNameScaleway, ScalewayID: "srv-1", Location: "fr-par-3", NetworkZone: "fr-par",
	}

	newTestProvider := func(t *testing.T, api *fakeAPI) *Provider {
		t.Helper()
		p, err := newProvider(api, testConfig())
		require.NoError(t, err)
		p.retryDelay = time.Millisecond
		return p
	}

	t.Run("moves", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		p := newTestProvider(t, api)

		require.NoError(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Equal(t, []*instancev2.AttachServerIPRequest{{
			Zone:        scw.ZoneFrPar3,
			ServerID:    "srv-1",
			IPID:        "ip-v4",
			MoveAllowed: true,
		}}, api.attaches)
	})

	t.Run("retries_transient", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{attachErrs: []error{
			&scw.TransientStateError{},
			&scw.ResourceLockedError{},
			&scw.ResponseError{StatusCode: http.StatusConflict},
		}}
		p := newTestProvider(t, api)

		require.NoError(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Len(t, api.attaches, 4)
	})

	t.Run("gives_up", func(t *testing.T) {
		t.Parallel()

		var errs []error
		for range assignAttempts + 1 {
			errs = append(errs, &scw.ResponseError{StatusCode: http.StatusServiceUnavailable})
		}
		api := &fakeAPI{attachErrs: errs}
		p := newTestProvider(t, api)

		require.Error(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Len(t, api.attaches, assignAttempts)
	})

	t.Run("no_retry_permanent", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{attachErrs: []error{&scw.ResponseError{StatusCode: http.StatusForbidden}}}
		p := newTestProvider(t, api)

		require.Error(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Len(t, api.attaches, 1)
	})

	t.Run("context_canceled", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{attachErrs: []error{&scw.TransientStateError{}}}
		p := newTestProvider(t, api)
		p.retryDelay = time.Hour

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, p.AssignFloatingIP(ctx, flip, srv), context.Canceled)
		assert.Len(t, api.attaches, 1)
	})

	t.Run("read_only", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		cfg := testConfig()
		cfg.ReadOnly = true
		p, err := newProvider(api, cfg)
		require.NoError(t, err)

		require.Error(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Empty(t, api.attaches)
	})

	t.Run("other_region", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		p := newTestProvider(t, api)

		other := srv
		other.Location = "nl-ams-1"
		other.NetworkZone = "nl-ams"
		require.Error(t, p.AssignFloatingIP(context.Background(), flip, other))
		assert.Empty(t, api.attaches)
	})

	t.Run("wrong_provider", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		p := newTestProvider(t, api)

		other := srv
		other.Provider = resource.ProviderNameMock
		require.ErrorIs(t, p.AssignFloatingIP(context.Background(), flip, other), resource.ErrWrongProvider)
		assert.Empty(t, api.attaches)
	})
}
