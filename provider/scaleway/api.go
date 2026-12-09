package scaleway

import (
	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	instancev2 "github.com/scaleway/scaleway-sdk-go/api/instance/v2alpha1"
	"github.com/scaleway/scaleway-sdk-go/api/ipam/v1"
	"github.com/scaleway/scaleway-sdk-go/scw"
)

// scalewayAPI is the subset of the Scaleway APIs used by the provider.
type scalewayAPI interface {
	// ListIPs lists IPs from the IPAM API.
	ListIPs(req *ipam.ListIPsRequest, opts ...scw.RequestOption) (*ipam.ListIPsResponse, error)
	// ListServers lists Instances from the Instance v1 API.
	ListServers(req *instance.ListServersRequest, opts ...scw.RequestOption) (*instance.ListServersResponse, error)
	// ListServersV2 lists Instances from the Instance v2alpha1 API, only used to check access to it.
	ListServersV2(
		req *instancev2.ListServersRequest, opts ...scw.RequestOption,
	) (*instancev2.ListServersResponse, error)
	// AttachServerIP attaches an IPAM IP to an Instance with the Instance v2alpha1 API.
	AttachServerIP(req *instancev2.AttachServerIPRequest, opts ...scw.RequestOption) (*instancev2.Server, error)
}

// apiClient implements scalewayAPI with the Scaleway SDK.
type apiClient struct {
	ipam       *ipam.API
	instance   *instance.API
	instanceV2 *instancev2.API
}

var _ scalewayAPI = apiClient{}

func newAPIClient(client *scw.Client) apiClient {
	return apiClient{
		ipam:       ipam.NewAPI(client),
		instance:   instance.NewAPI(client),
		instanceV2: instancev2.NewAPI(client),
	}
}

func (c apiClient) ListIPs(req *ipam.ListIPsRequest, opts ...scw.RequestOption) (*ipam.ListIPsResponse, error) {
	return c.ipam.ListIPs(req, opts...)
}

func (c apiClient) ListServers(
	req *instance.ListServersRequest, opts ...scw.RequestOption,
) (*instance.ListServersResponse, error) {
	return c.instance.ListServers(req, opts...)
}

func (c apiClient) ListServersV2(
	req *instancev2.ListServersRequest, opts ...scw.RequestOption,
) (*instancev2.ListServersResponse, error) {
	return c.instanceV2.ListServers(req, opts...)
}

func (c apiClient) AttachServerIP(
	req *instancev2.AttachServerIPRequest, opts ...scw.RequestOption,
) (*instancev2.Server, error) {
	return c.instanceV2.AttachServerIP(req, opts...)
}
