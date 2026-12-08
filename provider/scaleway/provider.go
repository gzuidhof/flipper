package scaleway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/gzuidhof/flipper/buildinfo"
	"github.com/gzuidhof/flipper/config/cfgmodel"
	"github.com/gzuidhof/flipper/resource"
	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	"github.com/scaleway/scaleway-sdk-go/scw"
	"golang.org/x/sync/errgroup"
)

var _ resource.Provider = (*Provider)(nil)

const (
	// assignAttempts is how often assigning an IP is tried when the API returns a transient error.
	assignAttempts = 5
	// defaultRetryDelay is the delay before the first retry, it doubles for every retry.
	defaultRetryDelay = 500 * time.Millisecond
)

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

	retryDelay time.Duration
}

// NewProvider creates a new Scaleway provider for a given group.
// It lists resources once to check that the API key is valid and can list resources.
func NewProvider(ctx context.Context, cfg cfgmodel.GroupConfig) (*Provider, error) {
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

	p, err := newProvider(instance.NewAPI(client), cfg)
	if err != nil {
		return nil, err
	}

	if err := p.checkAccess(ctx); err != nil {
		return nil, err
	}

	return p, nil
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

	return &Provider{api: api, cfg: cfg, zones: zones, retryDelay: defaultRetryDelay}, nil
}

// checkAccess lists a single IP and server in every zone, to fail early on an invalid API key or missing permissions.
// Other errors, e.g. an API outage, are only logged so they don't stop flipper from starting.
func (p *Provider) checkAccess(ctx context.Context) error {
	perPage := uint32(1)
	for _, zone := range p.zones {
		_, err := p.api.ListIPs(&instance.ListIPsRequest{
			Zone:    zone,
			Project: &p.cfg.Scaleway.ProjectID,
			PerPage: &perPage,
		}, scw.WithContext(ctx))
		if err == nil {
			_, err = p.api.ListServers(&instance.ListServersRequest{
				Zone:    zone,
				Project: &p.cfg.Scaleway.ProjectID,
				PerPage: &perPage,
			}, scw.WithContext(ctx))
		}
		if err == nil {
			continue
		}

		if isConfigError(err) {
			return fmt.Errorf("failed to list scaleway resources in %s, check the API key and its permissions: %w", zone, err)
		}
		slog.WarnContext(ctx, "Could not check Scaleway access, continuing",
			slog.String("zone", string(zone)),
			slog.String("error", err.Error()),
		)
	}
	return nil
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
			// Skip it rather than failing the poll, e.g. an IP that is still being provisioned.
			slog.WarnContext(ctx, "Skipping Scaleway IP",
				slog.String("ip_id", ip.ID),
				slog.String("error", err.Error()),
			)
			continue
		}
		floatingIPs = append(floatingIPs, flip)
	}

	servers := make([]resource.Server, 0, len(srvs))
	for _, srv := range srvs {
		if hasAnyTag(srv.Tags, sel.Servers.ExcludeTags) {
			continue
		}
		servers = append(servers, p.server(ctx, srv, floatingIPIDs))
	}

	return resource.Group{
		FloatingIPs: floatingIPs,
		Servers:     servers,
	}, nil
}

// listIPs lists the IPs in the project that have all selector tags.
// Tags are matched here and not by the API, so we don't depend on how the API matches multiple tags.
func (p *Provider) listIPs(ctx context.Context) ([]*instance.IP, error) {
	var result []*instance.IP
	for _, zone := range p.zones {
		resp, err := p.api.ListIPs(&instance.ListIPsRequest{
			Zone:    zone,
			Project: &p.cfg.Scaleway.ProjectID,
		}, scw.WithContext(ctx), scw.WithAllPages())
		if err != nil {
			return nil, fmt.Errorf("failed to list IPs in %s: %w", zone, err)
		}
		for _, ip := range resp.IPs {
			if ip != nil && hasAllTags(ip.Tags, p.cfg.Scaleway.FloatingIPs.Tags) {
				result = append(result, ip)
			}
		}
	}
	return result, nil
}

// listServers lists the servers in the project that have all selector tags.
func (p *Provider) listServers(ctx context.Context) ([]*instance.Server, error) {
	var result []*instance.Server
	for _, zone := range p.zones {
		resp, err := p.api.ListServers(&instance.ListServersRequest{
			Zone:    zone,
			Project: &p.cfg.Scaleway.ProjectID,
		}, scw.WithContext(ctx), scw.WithAllPages())
		if err != nil {
			return nil, fmt.Errorf("failed to list servers in %s: %w", zone, err)
		}
		for _, srv := range resp.Servers {
			if srv != nil && hasAllTags(srv.Tags, p.cfg.Scaleway.Servers.Tags) {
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
		return resource.FloatingIP{}, fmt.Errorf("IP has no address (state %s)", ip.State)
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
		Location:       string(ip.Zone),
		NetworkZone:    string(ip.Zone),
		IP:             addr,
		CurrentTarget:  currentTarget,
		ResourceIndex:  resourceIndexFromTags(ip.Tags),
		URL:            fmt.Sprintf("https://console.scaleway.com/instance/ips/%s/%s", ip.Zone, ip.ID),
	}, nil
}

func (p *Provider) server(ctx context.Context, srv *instance.Server, floatingIPIDs map[string]bool) resource.Server {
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
			if ipv6.IsValid() {
				continue
			}
			addr, err := targetIPv6Address(ip, srv.MacAddress)
			if err != nil {
				slog.WarnContext(ctx, "No IPv6 health check address for Scaleway server",
					slog.String("server_id", srv.ID),
					slog.String("server_name", srv.Name),
					slog.String("error", err.Error()),
				)
				continue
			}
			ipv6 = addr
		}
	}

	return resource.Server{
		Provider:      p.Name(),
		ScalewayID:    srv.ID,
		ServerName:    srv.Name,
		Location:      string(srv.Zone),
		NetworkZone:   string(srv.Zone),
		ResourceIndex: resourceIndexFromTags(srv.Tags),
		PublicIPv4:    ipv4,
		PublicIPv6:    ipv6,
		URL:           fmt.Sprintf("https://console.scaleway.com/instance/servers/%s/%s/overview", srv.Zone, srv.ID),
	}
}

// AssignFloatingIP targets a floating IP at a server.
// Transient API errors, e.g. while the IP or server is still being updated, are retried.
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

	req := &instance.UpdateIPRequest{
		Zone:   scw.Zone(flip.NetworkZone),
		IP:     flip.ScalewayID,
		Server: &instance.NullableStringValue{Value: srv.ScalewayID},
	}

	delay := p.retryDelay
	for attempt := 1; ; attempt++ {
		_, err := p.api.UpdateIP(req, scw.WithContext(ctx))
		if err == nil {
			return nil
		}
		if attempt >= assignAttempts || !isTransient(err) {
			return fmt.Errorf("failed to assign floating IP in scaleway after %d attempt(s): %w", attempt, err)
		}

		slog.WarnContext(ctx, "Transient error assigning Scaleway IP, retrying",
			slog.String("ip_id", flip.ScalewayID),
			slog.String("server_id", srv.ScalewayID),
			slog.Int("attempt", attempt),
			slog.String("error", err.Error()),
		)

		select {
		case <-ctx.Done():
			return fmt.Errorf("failed to assign floating IP in scaleway: %w (last error: %w)", ctx.Err(), err)
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// isTransient returns true for API errors that may succeed when retried.
func isTransient(err error) bool {
	var transientErr *scw.TransientStateError
	var lockedErr *scw.ResourceLockedError
	if errors.As(err, &transientErr) || errors.As(err, &lockedErr) {
		return true
	}

	var respErr *scw.ResponseError
	if errors.As(err, &respErr) {
		return respErr.StatusCode == http.StatusConflict ||
			respErr.StatusCode == http.StatusTooManyRequests ||
			respErr.StatusCode >= http.StatusInternalServerError
	}
	return false
}

// isConfigError returns true for API errors caused by the configuration, e.g. an invalid API key or project.
func isConfigError(err error) bool {
	var authErr *scw.DeniedAuthenticationError
	var permErr *scw.PermissionsDeniedError
	var argsErr *scw.InvalidArgumentsError
	if errors.As(err, &authErr) || errors.As(err, &permErr) || errors.As(err, &argsErr) {
		return true
	}

	var respErr *scw.ResponseError
	if errors.As(err, &respErr) {
		return respErr.StatusCode >= http.StatusBadRequest && respErr.StatusCode < http.StatusInternalServerError &&
			respErr.StatusCode != http.StatusRequestTimeout && respErr.StatusCode != http.StatusTooManyRequests
	}
	return false
}
