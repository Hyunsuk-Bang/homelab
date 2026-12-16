package unifi

import (
	"context"
	"net/http"
	"net/url"
)

// Network is a network as the Integration API reads and writes it. Create and Update send the
// booleans even when false: the API rejects a create that leaves them out.
type Network struct {
	ID         string    `json:"id,omitempty"`
	Name       string    `json:"name"`
	Management string    `json:"management"`
	Enabled    bool      `json:"enabled"`
	VlanID     int       `json:"vlanId"`
	Default    bool      `json:"default,omitempty"`
	Metadata   *Metadata `json:"metadata,omitempty"`

	CellularBackupEnabled bool `json:"cellularBackupEnabled"`
	InternetAccessEnabled bool `json:"internetAccessEnabled"`
	IsolationEnabled      bool `json:"isolationEnabled"`
	MdnsForwardingEnabled bool `json:"mdnsForwardingEnabled"`

	IPv4Configuration *IPv4Configuration `json:"ipv4Configuration,omitempty"`
	IPv6Configuration *IPv6Configuration `json:"ipv6Configuration,omitempty"`
	DHCPGuarding      *DHCPGuarding      `json:"dhcpGuarding,omitempty"`
	ZoneID            string             `json:"zoneId,omitempty"`
}

type Metadata struct {
	Origin       string `json:"origin"`
	Configurable bool   `json:"configurable"`
}

type DHCPGuarding struct {
	TrustedDHCPServerIPAddresses []string `json:"trustedDhcpServerIpAddresses"`
}

type IPv4Configuration struct {
	HostIPAddress    string `json:"hostIpAddress"`
	PrefixLength     int    `json:"prefixLength"`
	AutoScaleEnabled bool   `json:"autoScaleEnabled"`

	DHCPConfiguration *DHCPConfiguration `json:"dhcpConfiguration,omitempty"`

	AdditionalHostIPSubnets           []string      `json:"additionalHostIpSubnets,omitempty"`
	NATOutboundIPAddressConfiguration []NATOutbound `json:"natOutboundIpAddressConfiguration,omitempty"`
}

type DHCPConfiguration struct {
	Mode                         string   `json:"mode"`
	IPAddressRange               *IPRange `json:"ipAddressRange,omitempty"`
	LeaseTimeSeconds             int      `json:"leaseTimeSeconds,omitempty"`
	DomainName                   string   `json:"domainName,omitempty"`
	PingConflictDetectionEnabled bool     `json:"pingConflictDetectionEnabled,omitempty"`
	DHCPServerIPAddresses        []string `json:"dhcpServerIpAddresses,omitempty"`
}

type IPRange struct {
	Start string `json:"start"`
	Stop  string `json:"stop"`
}

type NATOutbound struct {
	Type                   string `json:"type"`
	WANInterfaceID         string `json:"wanInterfaceId"`
	IPAddressSelectionMode string `json:"ipAddressSelectionMode"`
}

type IPv6Configuration struct {
	InterfaceType                  string                   `json:"interfaceType"`
	PrefixDelegationWANInterfaceID string                   `json:"prefixDelegationWanInterfaceId,omitempty"`
	AdditionalHostIPSubnets        []string                 `json:"additionalHostIpSubnets,omitempty"`
	DNSServerIPAddressesOverride   []string                 `json:"dnsServerIpAddressesOverride,omitempty"`
	ClientAddressAssignment        *ClientAddressAssignment `json:"clientAddressAssignment,omitempty"`
	RouterAdvertisement            *RouterAdvertisement     `json:"routerAdvertisement,omitempty"`
}

type ClientAddressAssignment struct {
	DHCPConfiguration *IPv6DHCPConfiguration `json:"dhcpConfiguration,omitempty"`
	SLAACEnabled      bool                   `json:"slaacEnabled"`
}

type IPv6DHCPConfiguration struct {
	IPAddressSuffixRange *IPRange `json:"ipAddressSuffixRange,omitempty"`
	LeaseTimeSeconds     int      `json:"leaseTimeSeconds,omitempty"`
}

type RouterAdvertisement struct {
	Priority string `json:"priority"`
}

type Networks = Page[Network]

const (
	ManagementGateway = "GATEWAY"

	OriginUserDefined = "USER_DEFINED"
)

func (n *Network) UserDefined() bool {
	return n.Metadata != nil && n.Metadata.Origin == OriginUserDefined
}

func (sc *SiteClient) Networks(ctx context.Context, opts ListOption) (*Networks, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, opts.withQuery(sc.url+"/networks"), nil)
	if err != nil {
		return nil, err
	}
	var nets Networks
	if err := sc.Do(ctx, req, &nets); err != nil {
		return nil, err
	}
	return &nets, nil
}

func (sc *SiteClient) CreateNetwork(ctx context.Context, n *Network) (*Network, error) {
	req, err := newRequest(ctx, http.MethodPost, sc.url+"/networks", n)
	if err != nil {
		return nil, err
	}
	var created Network
	if err := sc.Do(ctx, req, &created); err != nil {
		return nil, err
	}
	return &created, nil
}

type NetworkClient struct {
	networkID string
	url       string
	*SiteClient
}

func (sc *SiteClient) Network(id string) *NetworkClient {
	return &NetworkClient{
		id,
		sc.url + "/networks/" + url.PathEscape(id),
		sc,
	}
}

func (nc *NetworkClient) Get(ctx context.Context) (*Network, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, nc.url, nil)
	if err != nil {
		return nil, err
	}
	var n Network
	if err := nc.Do(ctx, req, &n); err != nil {
		return nil, err
	}
	return &n, nil
}

func (nc *NetworkClient) Update(ctx context.Context, n *Network) (*Network, error) {
	req, err := newRequest(ctx, http.MethodPut, nc.url, n)
	if err != nil {
		return nil, err
	}
	var updated Network
	if err := nc.Do(ctx, req, &updated); err != nil {
		return nil, err
	}
	return &updated, nil
}

type DeleteNetworkOptions struct {
	Force bool
}

func (nc *NetworkClient) Delete(ctx context.Context, opts DeleteNetworkOptions) error {
	u := nc.url
	if opts.Force {
		u += "?force=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	return nc.Do(ctx, req, nil)
}
