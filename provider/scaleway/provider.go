package scaleway

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/gzuidhof/flipper/buildinfo"
	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/resource"
	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	"github.com/scaleway/scaleway-sdk-go/scw"
	"golang.org/x/sync/errgroup"
)

var _ resource.Provider = (*Provider)(nil)

// instanceAPI is the subset of the Scaleway Instance API used by the provider.
type instanceAPI interface {
	ListIPs(req *instance.ListIPsRequest, opts ...scw.RequestOption) (*instance.ListIPsResponse, error)
	ListServers(req *instance.ListServersRequest, opts ...scw.RequestOption) (*instance.ListServersResponse, error)
	UpdateIP(req *instance.UpdateIPRequest, opts ...scw.RequestOption) (*instance.UpdateIPResponse, error)
}

// Provider wraps a Scaleway Instance API client.
type Provider struct {
	api instanceAPI

	cfg   cfgmodel.GroupConfig
	zones []scw.Zone
}

// NewProvider creates a new Scaleway provider for a given group.
func NewProvider(cfg cfgmodel.GroupConfig) (*Provider, error) {
	if cfg.Scaleway == nil {
		return nil, fmt.Errorf("scaleway config is required")
	}

	client, err := scw.NewClient(
		scw.WithAuth(cfg.Scaleway.AccessKey, cfg.Scaleway.SecretKey),
		scw.WithDefaultProjectID(cfg.Scaleway.ProjectID),
		scw.WithUserAgent("flipper/"+buildinfo.Version()),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create scaleway client: %w", err)
	}

	return newProvider(instance.NewAPI(client), cfg)
}

func newProvider(api instanceAPI, cfg cfgmodel.GroupConfig) (*Provider, error) {
	if cfg.Scaleway == nil {
		return nil, fmt.Errorf("scaleway config is required")
	}
	if len(cfg.Scaleway.Zones) == 0 {
		return nil, fmt.Errorf("at least one scaleway zone is required")
	}

	zones := make([]scw.Zone, 0, len(cfg.Scaleway.Zones))
	for _, z := range cfg.Scaleway.Zones {
		zone, err := scw.ParseZone(z)
		if err != nil {
			return nil, fmt.Errorf("invalid scaleway zone %q: %w", z, err)
		}
		zones = append(zones, zone)
	}

	return &Provider{api: api, cfg: cfg, zones: zones}, nil
}

// Name returns the name of the Scaleway provider, "scaleway".
func (p *Provider) Name() resource.ProviderName {
	return resource.ProviderNameScaleway
}

// Poll returns the current resources in the provider.
func (p *Provider) Poll(ctx context.Context) (resource.Group, error) {
	var ips []*instance.IP
	var srvs []*instance.Server

	errgp, ctx := errgroup.WithContext(ctx)
	errgp.Go(func() error {
		var err error
		ips, err = p.listIPs(ctx)
		return err
	})
	errgp.Go(func() error {
		var err error
		srvs, err = p.listServers(ctx)
		return err
	})
	if err := errgp.Wait(); err != nil {
		return resource.Group{}, fmt.Errorf("failed to poll Scaleway: %w", err)
	}

	sel := p.cfg.Scaleway

	// Attached floating IPs are also listed in the server's public IPs, those are not the server's own.
	floatingIPIDs := make(map[string]bool, len(ips))
	for _, ip := range ips {
		floatingIPIDs[ip.ID] = true
	}

	floatingIPs := make([]resource.FloatingIP, 0, len(ips))
	for _, ip := range ips {
		if hasAnyTag(ip.Tags, sel.FloatingIPs.ExcludeTags) {
			continue
		}
		flip, err := p.floatingIP(ip)
		if err != nil {
			return resource.Group{}, err
		}
		floatingIPs = append(floatingIPs, flip)
	}

	servers := make([]resource.Server, 0, len(srvs))
	for _, srv := range srvs {
		if hasAnyTag(srv.Tags, sel.Servers.ExcludeTags) {
			continue
		}
		servers = append(servers, p.server(srv, floatingIPIDs))
	}

	return resource.Group{
		FloatingIPs: floatingIPs,
		Servers:     servers,
	}, nil
}

func (p *Provider) listIPs(ctx context.Context) ([]*instance.IP, error) {
	sel := p.cfg.Scaleway.FloatingIPs

	var result []*instance.IP
	for _, zone := range p.zones {
		resp, err := p.api.ListIPs(&instance.ListIPsRequest{
			Zone:    zone,
			Project: &p.cfg.Scaleway.ProjectID,
			Tags:    sel.Tags,
		}, scw.WithContext(ctx), scw.WithAllPages())
		if err != nil {
			return nil, fmt.Errorf("failed to list IPs in %s: %w", zone, err)
		}
		for _, ip := range resp.IPs {
			// The API already filters on tags, this guards against it matching any instead of all.
			if ip != nil && hasAllTags(ip.Tags, sel.Tags) {
				result = append(result, ip)
			}
		}
	}
	return result, nil
}

func (p *Provider) listServers(ctx context.Context) ([]*instance.Server, error) {
	sel := p.cfg.Scaleway.Servers

	var result []*instance.Server
	for _, zone := range p.zones {
		resp, err := p.api.ListServers(&instance.ListServersRequest{
			Zone:    zone,
			Project: &p.cfg.Scaleway.ProjectID,
			Tags:    sel.Tags,
		}, scw.WithContext(ctx), scw.WithAllPages())
		if err != nil {
			return nil, fmt.Errorf("failed to list servers in %s: %w", zone, err)
		}
		for _, srv := range resp.Servers {
			if srv != nil && hasAllTags(srv.Tags, sel.Tags) {
				result = append(result, srv)
			}
		}
	}
	return result, nil
}

func (p *Provider) floatingIP(ip *instance.IP) (resource.FloatingIP, error) {
	addr := addrFromIP(ip.Address)
	if !addr.IsValid() {
		// Routed IPv6 flexible IPs only have a prefix.
		addr = addrFromIP(ip.Prefix.IP)
	}
	if !addr.IsValid() {
		return resource.FloatingIP{}, fmt.Errorf("scaleway IP %s has no address", ip.ID)
	}

	name, ok := tagValue(ip.Tags, tagKeyName)
	if !ok {
		name = addr.String()
	}

	currentTarget := ""
	if ip.Server != nil {
		currentTarget = ip.Server.ID
	}

	return resource.FloatingIP{
		Provider:       p.Name(),
		ScalewayID:     ip.ID,
		FloatingIPName: name,
		Location:       location(ip.Tags, ip.Zone),
		NetworkZone:    string(ip.Zone),
		IP:             addr,
		CurrentTarget:  currentTarget,
		ResourceIndex:  resourceIndexFromTags(ip.Tags),
		URL:            fmt.Sprintf("https://console.scaleway.com/instance/ips/%s/%s", ip.Zone, ip.ID),
	}, nil
}

func (p *Provider) server(srv *instance.Server, floatingIPIDs map[string]bool) resource.Server {
	var ipv4, ipv6 netip.Addr
	for _, ip := range srv.PublicIPs {
		if ip == nil || floatingIPIDs[ip.ID] {
			continue
		}
		switch ip.Family {
		case instance.ServerIPIPFamilyInet:
			if !ipv4.IsValid() {
				ipv4 = addrFromIP(ip.Address)
			}
		case instance.ServerIPIPFamilyInet6:
			if !ipv6.IsValid() {
				ipv6 = targetIPv6Address(ip, srv.MacAddress)
			}
		}
	}

	return resource.Server{
		Provider:      p.Name(),
		ScalewayID:    srv.ID,
		ServerName:    srv.Name,
		Location:      location(srv.Tags, srv.Zone),
		NetworkZone:   string(srv.Zone),
		ResourceIndex: resourceIndexFromTags(srv.Tags),
		PublicIPv4:    ipv4,
		PublicIPv6:    ipv6,
		URL:           fmt.Sprintf("https://console.scaleway.com/instance/servers/%s/%s/overview", srv.Zone, srv.ID),
	}
}

// location returns the value of the `location` tag, falling back to the zone.
func location(tags []string, zone scw.Zone) string {
	if loc, ok := tagValue(tags, tagKeyLocation); ok && loc != "" {
		return loc
	}
	return string(zone)
}

// AssignFloatingIP targets a floating IP at a server.
func (p *Provider) AssignFloatingIP(ctx context.Context, flip resource.FloatingIP, srv resource.Server) error {
	// We check this elsewhere too, but it won't hurt to check here as well.
	if p.cfg.ReadOnly {
		return fmt.Errorf("provider is read-only")
	}

	if flip.Provider != p.Name() {
		return fmt.Errorf("floating IP is not from scaleway: %w", resource.ErrWrongProvider)
	}

	if srv.Provider != p.Name() {
		return fmt.Errorf("server is not from scaleway: %w", resource.ErrWrongProvider)
	}

	if flip.NetworkZone != srv.NetworkZone {
		return fmt.Errorf("floating IP in %s can not be assigned to server in %s", flip.NetworkZone, srv.NetworkZone)
	}

	_, err := p.api.UpdateIP(&instance.UpdateIPRequest{
		Zone:   scw.Zone(flip.NetworkZone),
		IP:     flip.ScalewayID,
		Server: &instance.NullableStringValue{Value: srv.ScalewayID},
	}, scw.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("failed to assign floating IP in scaleway: %w", err)
	}

	return nil
}
