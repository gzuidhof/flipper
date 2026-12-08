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
	"github.com/scaleway/scaleway-sdk-go/scw"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeAPI struct {
	ips     []*instance.IP
	servers []*instance.Server

	ipRequests     []*instance.ListIPsRequest
	serverRequests []*instance.ListServersRequest
	updates        []*instance.UpdateIPRequest

	listErr error
	// updateErrs are returned by successive UpdateIP calls, nil once exhausted.
	updateErrs []error
}

func (f *fakeAPI) ListIPs(req *instance.ListIPsRequest, _ ...scw.RequestOption) (*instance.ListIPsResponse, error) {
	f.ipRequests = append(f.ipRequests, req)
	if f.listErr != nil {
		return nil, f.listErr
	}
	var ips []*instance.IP
	for _, ip := range f.ips {
		if ip.Zone == req.Zone {
			ips = append(ips, ip)
		}
	}
	return &instance.ListIPsResponse{IPs: ips}, nil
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

func (f *fakeAPI) UpdateIP(req *instance.UpdateIPRequest, _ ...scw.RequestOption) (*instance.UpdateIPResponse, error) {
	f.updates = append(f.updates, req)
	if len(f.updateErrs) > 0 {
		err := f.updateErrs[0]
		f.updateErrs = f.updateErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	return &instance.UpdateIPResponse{}, nil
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

func testAPI() *fakeAPI {
	floatingV4 := &instance.IP{
		ID:      "ip-v4",
		Address: net.ParseIP("51.15.0.10"),
		Zone:    scw.ZoneFrPar1,
		Tags:    []string{"role=lb-floating-ip", "location=par1", "resource_index=0", "name=flip-v4-0"},
		Server:  &instance.ServerSummary{ID: "srv-0"},
		Type:    instance.IPTypeRoutedIPv4,
	}
	_, v6Prefix, _ := net.ParseCIDR("2001:db8:1::/64")
	floatingV6 := &instance.IP{
		ID:     "ip-v6",
		Prefix: scw.IPNet{IPNet: *v6Prefix},
		Zone:   scw.ZoneFrPar1,
		Tags:   []string{"role=lb-floating-ip"},
		Type:   instance.IPTypeRoutedIPv6,
	}
	disabled := &instance.IP{
		ID:      "ip-disabled",
		Address: net.ParseIP("51.15.0.11"),
		Zone:    scw.ZoneFrPar1,
		Tags:    []string{"role=lb-floating-ip", "flipper_disable"},
	}
	pending := &instance.IP{
		ID:    "ip-pending",
		Zone:  scw.ZoneFrPar1,
		Tags:  []string{"role=lb-floating-ip"},
		State: instance.IPStatePending,
	}
	// Not all selector tags, the API returns everything in the project.
	partial := &instance.IP{
		ID:      "ip-other",
		Address: net.ParseIP("51.15.0.12"),
		Zone:    scw.ZoneFrPar1,
		Tags:    []string{"role=other"},
	}

	srv0 := &instance.Server{
		ID:         "srv-0",
		Name:       "lb-0",
		Zone:       scw.ZoneFrPar1,
		Tags:       []string{"role=lb", "location=par1", "resource_index=0"},
		MacAddress: "de:00:00:12:34:56",
		PublicIPs: []*instance.ServerIP{
			// The attached floating IP comes first, it must not be used as the server's own address.
			{ID: "ip-v4", Address: net.ParseIP("51.15.0.10"), Netmask: "32", Family: instance.ServerIPIPFamilyInet},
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
		ips:     []*instance.IP{floatingV4, floatingV6, disabled, pending, partial},
		servers: []*instance.Server{srv0, srvDisabled},
	}
}

func TestPoll(t *testing.T) {
	t.Parallel()

	api := testAPI()
	p, err := newProvider(api, testConfig())
	require.NoError(t, err)

	group, err := p.Poll(context.Background())
	require.NoError(t, err)

	require.Len(t, api.ipRequests, 1)
	assert.Equal(t, scw.ZoneFrPar1, api.ipRequests[0].Zone)
	assert.Equal(t, projectID, *api.ipRequests[0].Project)
	assert.Empty(t, api.ipRequests[0].Tags)
	require.Len(t, api.serverRequests, 1)
	assert.Empty(t, api.serverRequests[0].Tags)

	assert.Equal(t, []resource.FloatingIP{
		{
			Provider:       resource.ProviderNameScaleway,
			ScalewayID:     "ip-v4",
			FloatingIPName: "flip-v4-0",
			Location:       "fr-par-1",
			NetworkZone:    "fr-par-1",
			IP:             netip.MustParseAddr("51.15.0.10"),
			CurrentTarget:  "srv-0",
			ResourceIndex:  0,
			URL:            "https://console.scaleway.com/instance/ips/fr-par-1/ip-v4",
		},
		{
			Provider:       resource.ProviderNameScaleway,
			ScalewayID:     "ip-v6",
			FloatingIPName: "2001:db8:1::",
			Location:       "fr-par-1",
			NetworkZone:    "fr-par-1",
			IP:             netip.MustParseAddr("2001:db8:1::"),
			CurrentTarget:  "",
			ResourceIndex:  -1,
			URL:            "https://console.scaleway.com/instance/ips/fr-par-1/ip-v6",
		},
	}, group.FloatingIPs)

	assert.Equal(t, []resource.Server{
		{
			Provider:      resource.ProviderNameScaleway,
			ScalewayID:    "srv-0",
			ServerName:    "lb-0",
			Location:      "fr-par-1",
			NetworkZone:   "fr-par-1",
			ResourceIndex: 0,
			PublicIPv4:    netip.MustParseAddr("51.15.0.1"),
			PublicIPv6:    netip.MustParseAddr("2001:db8:2:0:dc00:ff:fe12:3456"),
			URL:           "https://console.scaleway.com/instance/servers/fr-par-1/srv-0/overview",
		},
	}, group.Servers)
}

func TestPollMultipleZones(t *testing.T) {
	t.Parallel()

	api := testAPI()
	api.servers = append(api.servers, &instance.Server{
		ID:   "srv-ams",
		Name: "lb-ams",
		Zone: scw.ZoneNlAms1,
		Tags: []string{"role=lb"},
	})

	cfg := testConfig()
	cfg.Scaleway.Zones = []string{"fr-par-1", "nl-ams-1"}
	p, err := newProvider(api, cfg)
	require.NoError(t, err)

	group, err := p.Poll(context.Background())
	require.NoError(t, err)

	assert.Len(t, api.ipRequests, 2)
	assert.Len(t, api.serverRequests, 2)
	require.Len(t, group.Servers, 2)
	assert.Equal(t, "nl-ams-1", group.Servers[1].NetworkZone)
}

func TestPollError(t *testing.T) {
	t.Parallel()

	api := testAPI()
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
	assert.Equal(t, uint32(1), *api.ipRequests[0].PerPage)
	require.Len(t, api.serverRequests, 1)

	for _, err := range []error{
		&scw.PermissionsDeniedError{},
		&scw.DeniedAuthenticationError{},
		&scw.ResponseError{StatusCode: http.StatusUnauthorized},
	} {
		api.listErr = err
		require.ErrorIs(t, p.checkAccess(context.Background()), err)
	}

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

	flip := resource.FloatingIP{Provider: resource.ProviderNameScaleway, ScalewayID: "ip-v4", NetworkZone: "fr-par-1"}
	srv := resource.Server{Provider: resource.ProviderNameScaleway, ScalewayID: "srv-1", NetworkZone: "fr-par-1"}

	t.Run("assigns", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		p, err := newProvider(api, testConfig())
		require.NoError(t, err)

		require.NoError(t, p.AssignFloatingIP(context.Background(), flip, srv))
		require.Len(t, api.updates, 1)
		assert.Equal(t, scw.ZoneFrPar1, api.updates[0].Zone)
		assert.Equal(t, "ip-v4", api.updates[0].IP)
		assert.Equal(t, &instance.NullableStringValue{Value: "srv-1"}, api.updates[0].Server)
	})

	newTestProvider := func(t *testing.T, api *fakeAPI) *Provider {
		t.Helper()
		p, err := newProvider(api, testConfig())
		require.NoError(t, err)
		p.retryDelay = time.Millisecond
		return p
	}

	t.Run("retries_transient", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{updateErrs: []error{
			&scw.TransientStateError{},
			&scw.ResourceLockedError{},
			&scw.ResponseError{StatusCode: http.StatusConflict},
		}}
		p := newTestProvider(t, api)

		require.NoError(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Len(t, api.updates, 4)
	})

	t.Run("gives_up", func(t *testing.T) {
		t.Parallel()

		var errs []error
		for range assignAttempts + 1 {
			errs = append(errs, &scw.ResponseError{StatusCode: http.StatusServiceUnavailable})
		}
		api := &fakeAPI{updateErrs: errs}
		p := newTestProvider(t, api)

		require.Error(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Len(t, api.updates, assignAttempts)
	})

	t.Run("no_retry_permanent", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{updateErrs: []error{&scw.ResponseError{StatusCode: http.StatusForbidden}}}
		p := newTestProvider(t, api)

		require.Error(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Len(t, api.updates, 1)
	})

	t.Run("context_canceled", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{updateErrs: []error{&scw.TransientStateError{}}}
		p := newTestProvider(t, api)
		p.retryDelay = time.Hour

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, p.AssignFloatingIP(ctx, flip, srv), context.Canceled)
		assert.Len(t, api.updates, 1)
	})

	t.Run("read_only", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		cfg := testConfig()
		cfg.ReadOnly = true
		p, err := newProvider(api, cfg)
		require.NoError(t, err)

		require.Error(t, p.AssignFloatingIP(context.Background(), flip, srv))
		assert.Empty(t, api.updates)
	})

	t.Run("other_zone", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		p, err := newProvider(api, testConfig())
		require.NoError(t, err)

		other := srv
		other.NetworkZone = "nl-ams-1"
		require.Error(t, p.AssignFloatingIP(context.Background(), flip, other))
		assert.Empty(t, api.updates)
	})

	t.Run("wrong_provider", func(t *testing.T) {
		t.Parallel()

		api := &fakeAPI{}
		p, err := newProvider(api, testConfig())
		require.NoError(t, err)

		other := srv
		other.Provider = resource.ProviderNameMock
		require.ErrorIs(t, p.AssignFloatingIP(context.Background(), flip, other), resource.ErrWrongProvider)
		assert.Empty(t, api.updates)
	})
}
