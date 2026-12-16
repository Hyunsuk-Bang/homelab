/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package network

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

type UnifiConfig struct {
	URL    string
	APIKey string
	// Site is a site UUID or a legacy site name ("default"), resolved to its UUID on first use.
	Site               string
	InsecureSkipVerify bool
	// Firewall enables tenant isolation rules (legacy firewall, see unifi_firewall.go).
	Firewall bool
}

// UnifiClient manages tenant networks via the UniFi Network Integration API, and
// isolation via the classic controller API (the Integration API only covers the
// zone-based firewall).
type UnifiClient struct {
	cfg  UnifiConfig
	http *http.Client

	siteMu   sync.Mutex
	siteID   string
	siteName string // legacy name ("default") used by the classic API

	// fwMu serializes read-modify-write of the shared address groups.
	fwMu sync.Mutex
}

func NewUnifi(cfg UnifiConfig) *UnifiClient {
	return &UnifiClient{
		cfg: cfg,
		http: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify}, //nolint:gosec // homelab self-signed
			},
		},
	}
}

func (u *UnifiClient) Name() string { return "unifi" }

// Networks named with legacyNamePrefix (older operator versions) are adopted and renamed.
const (
	ownerPrefix      = "caas-hbang"
	legacyNamePrefix = "caas-vlan-"
)

func networkName(vlan int) string { return fmt.Sprintf("%s-vlan-%d", ownerPrefix, vlan) }

func ownedName(name string) bool {
	return strings.HasPrefix(name, ownerPrefix) || strings.HasPrefix(name, legacyNamePrefix)
}

const (
	managementGateway = "GATEWAY"
	originUserDefined = "USER_DEFINED"
)

type UnifiNetwork struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Management string `json:"management"`
	Enabled    bool   `json:"enabled"`
	VLANID     int    `json:"vlanId"`
	Default    bool   `json:"default"`
	Metadata   struct {
		Origin string `json:"origin"`
	} `json:"metadata"`
	InternetAccessEnabled bool             `json:"internetAccessEnabled"`
	IsolationEnabled      bool             `json:"isolationEnabled"`
	CellularBackupEnabled bool             `json:"cellularBackupEnabled"`
	MDNSForwardingEnabled bool             `json:"mdnsForwardingEnabled"`
	IPv4Config            *UnifiIpv4Config `json:"ipv4Configuration,omitempty"`
}

type UnifiCreateRequest struct {
	Management            string           `json:"management"`
	Name                  string           `json:"name"`
	Enabled               bool             `json:"enabled"`
	VLANID                int              `json:"vlanId"`
	IPv4Config            *UnifiIpv4Config `json:"ipv4Configuration,omitempty"`
	InternetAccessEnabled bool             `json:"internetAccessEnabled"`
	IsolationEnabled      bool             `json:"isolationEnabled"`
	// The API rejects creates that omit these, so they are always sent.
	CellularBackupEnabled bool `json:"cellularBackupEnabled"`
	MDNSForwardingEnabled bool `json:"mdnsForwardingEnabled"`
}

type UnifiIpv4Config struct {
	HostIPAddress    string `json:"hostIpAddress"`
	PrefixLength     int    `json:"prefixLength"`
	AutoScaleEnabled bool   `json:"autoScaleEnabled"`
	// Opaque: we never run DHCP (capmox assigns static IPs), so it is only ever omitted.
	DHCPConfiguration json.RawMessage `json:"dhcpConfiguration,omitempty"`
}

func (u *UnifiClient) EnsureNetwork(ctx context.Context, spec Spec) (Status, error) {
	st, err := u.ensureVLAN(ctx, spec)
	if err != nil {
		return st, err
	}
	if !u.cfg.Firewall {
		st.Message += " (firewall disabled)"
		return st, nil
	}
	fw, err := u.ensureFirewall(ctx, spec)
	if err != nil {
		return Status{ResourceRefs: st.ResourceRefs}, fmt.Errorf("firewall: %w", err)
	}
	st.Message += "; " + fw
	return st, nil
}

func (u *UnifiClient) ensureVLAN(ctx context.Context, spec Spec) (Status, error) {
	log := logf.FromContext(ctx)
	if spec.VLAN < 2 || spec.VLAN > 4009 {
		return Status{}, fmt.Errorf("vlan %d out of range for UniFi (2-4009)", spec.VLAN)
	}
	prefix, err := prefixOf(spec.Subnet)
	if err != nil {
		return Status{}, err
	}
	desired := UnifiCreateRequest{
		Management: managementGateway,
		Name:       networkName(spec.VLAN),
		Enabled:    true,
		VLANID:     spec.VLAN,
		IPv4Config: &UnifiIpv4Config{
			HostIPAddress: spec.Gateway,
			PrefixLength:  prefix,
		},
		InternetAccessEnabled: spec.Isolation.AllowInternet,
		IsolationEnabled:      false, // would also block the tenant → control-plane path
	}

	siteID, err := u.site(ctx)
	if err != nil {
		return Status{}, err
	}
	existing, err := u.findByVLAN(ctx, siteID, spec.VLAN)
	if err != nil {
		return Status{}, err
	}
	if existing != nil && !ownedName(existing.Name) {
		return Status{}, fmt.Errorf("VLAN %d already used by unmanaged UniFi network %q", spec.VLAN, existing.Name)
	}

	if existing == nil {
		var created UnifiNetwork
		if err := u.request(ctx, http.MethodPost, sitePath(siteID, "networks"), desired, &created); err != nil {
			return Status{}, fmt.Errorf("create network: %w", err)
		}
		log.Info("unifi: created network", "vlan", spec.VLAN, "name", desired.Name, "id", created.ID)
		return Status{Ready: true, Message: "network created", ResourceRefs: map[string]string{"networkId": created.ID}}, nil
	}

	// List entries are overviews without the configuration.
	var current UnifiNetwork
	if err := u.request(ctx, http.MethodGet, sitePath(siteID, "networks", existing.ID), nil, &current); err != nil {
		return Status{}, fmt.Errorf("get network %s: %w", existing.ID, err)
	}
	if !matches(&current, &desired) {
		if err := u.request(ctx, http.MethodPut, sitePath(siteID, "networks", existing.ID), desired, nil); err != nil {
			return Status{}, fmt.Errorf("update network: %w", err)
		}
		log.Info("unifi: updated network", "vlan", spec.VLAN, "name", desired.Name, "id", existing.ID)
	}
	return Status{Ready: true, Message: "network present", ResourceRefs: map[string]string{"networkId": existing.ID}}, nil
}

func matches(cur *UnifiNetwork, want *UnifiCreateRequest) bool {
	if cur.Name != want.Name || cur.Management != want.Management || cur.Enabled != want.Enabled ||
		cur.VLANID != want.VLANID || cur.InternetAccessEnabled != want.InternetAccessEnabled ||
		cur.IsolationEnabled != want.IsolationEnabled || cur.CellularBackupEnabled != want.CellularBackupEnabled ||
		cur.MDNSForwardingEnabled != want.MDNSForwardingEnabled {
		return false
	}
	c, w := cur.IPv4Config, want.IPv4Config
	if c == nil || w == nil {
		return c == w
	}
	return c.HostIPAddress == w.HostIPAddress && c.PrefixLength == w.PrefixLength &&
		c.AutoScaleEnabled == w.AutoScaleEnabled && isAbsent(c.DHCPConfiguration) == isAbsent(w.DHCPConfiguration)
}

func isAbsent(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

// DeleteNetwork drops the tenant from the firewall groups first, then deletes its network.
func (u *UnifiClient) DeleteNetwork(ctx context.Context, spec Spec) error {
	if u.cfg.Firewall {
		if err := u.removeFirewall(ctx, spec); err != nil {
			return fmt.Errorf("firewall: %w", err)
		}
	}
	ref := spec.Ref
	siteID, err := u.site(ctx)
	if err != nil {
		return err
	}
	existing, err := u.findByVLAN(ctx, siteID, ref.VLAN)
	if err != nil {
		return err
	}
	if existing == nil || !ownedName(existing.Name) {
		return nil
	}
	err = u.request(ctx, http.MethodDelete, sitePath(siteID, "networks", existing.ID), nil, nil)
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("delete network: %w", err)
	}
	logf.FromContext(ctx).Info("unifi: deleted network", "vlan", ref.VLAN, "name", existing.Name, "id", existing.ID)
	return nil
}

func (u *UnifiClient) findByVLAN(ctx context.Context, siteID string, vlan int) (*UnifiNetwork, error) {
	nets, err := listAll[UnifiNetwork](ctx, u, sitePath(siteID, "networks"))
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	for i := range nets {
		n := &nets[i]
		if n.Default || n.Metadata.Origin != originUserDefined {
			continue
		}
		if n.VLANID == vlan {
			return n, nil
		}
	}
	return nil, nil
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type unifiSite struct {
	ID                string `json:"id"`
	InternalReference string `json:"internalReference"`
	Name              string `json:"name"`
}

// site returns the site UUID used by the Integration API.
func (u *UnifiClient) site(ctx context.Context) (string, error) {
	u.siteMu.Lock()
	defer u.siteMu.Unlock()
	if u.siteID != "" {
		return u.siteID, nil
	}
	ref := u.cfg.Site
	if ref == "" {
		ref = "default"
	}
	if uuidRE.MatchString(ref) {
		u.siteID = ref
		return ref, nil
	}
	return u.resolveSiteLocked(ctx, ref)
}

// legacySite returns the site's internal name ("default") used by the classic API.
func (u *UnifiClient) legacySite(ctx context.Context) (string, error) {
	u.siteMu.Lock()
	defer u.siteMu.Unlock()
	if u.siteName != "" {
		return u.siteName, nil
	}
	ref := u.cfg.Site
	if ref == "" {
		ref = "default"
	}
	if _, err := u.resolveSiteLocked(ctx, ref); err != nil {
		return "", err
	}
	return u.siteName, nil
}

func (u *UnifiClient) resolveSiteLocked(ctx context.Context, ref string) (string, error) {
	sites, err := listAll[unifiSite](ctx, u, "/sites")
	if err != nil {
		return "", fmt.Errorf("list sites: %w", err)
	}
	for _, s := range sites {
		if s.ID == ref || s.InternalReference == ref || strings.EqualFold(s.Name, ref) {
			u.siteID, u.siteName = s.ID, s.InternalReference
			return s.ID, nil
		}
	}
	return "", fmt.Errorf("unifi site %q not found", ref)
}

func sitePath(siteID string, parts ...string) string {
	segs := append([]string{"sites", siteID}, parts...)
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return "/" + strings.Join(segs, "/")
}

const pageLimit = 200

type page[T any] struct {
	Offset     int `json:"offset"`
	Limit      int `json:"limit"`
	Count      int `json:"count"`
	TotalCount int `json:"totalCount"`
	Data       []T `json:"data"`
}

func listAll[T any](ctx context.Context, u *UnifiClient, path string) ([]T, error) {
	var out []T
	for offset := 0; ; {
		var p page[T]
		q := url.Values{"offset": {fmt.Sprint(offset)}, "limit": {fmt.Sprint(pageLimit)}}
		if err := u.request(ctx, http.MethodGet, path+"?"+q.Encode(), nil, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Data...)
		offset += len(p.Data)
		if len(p.Data) == 0 || offset >= p.TotalCount {
			return out, nil
		}
	}
}

type httpError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("unifi %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func isNotFound(err error) bool {
	he, ok := err.(*httpError)
	return ok && he.Status == http.StatusNotFound
}

func (u *UnifiClient) request(ctx context.Context, method, path string, payload, out any) error {
	buf, err := u.do(ctx, method, "/proxy/network/integration/v1", path, payload)
	if err != nil {
		return err
	}
	if out != nil && len(bytes.TrimSpace(buf)) > 0 {
		if err := json.Unmarshal(buf, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

// do sends one request below base and returns the body of a 2xx response.
func (u *UnifiClient) do(ctx context.Context, method, base, path string, payload any) ([]byte, error) {
	endpoint := strings.TrimRight(u.cfg.URL, "/") + base + path
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-KEY", u.cfg.APIKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := u.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	buf, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpError{Method: method, Path: path, Status: resp.StatusCode, Body: truncate(string(buf), 300)}
	}
	return buf, nil
}

func prefixOf(cidr string) (int, error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return 0, fmt.Errorf("invalid subnet %q: %w", cidr, err)
	}
	ones, _ := ipnet.Mask.Size()
	if ones < 8 || ones > 30 {
		return 0, fmt.Errorf("subnet %q prefix /%d out of range for UniFi (8-30)", cidr, ones)
	}
	return ones, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
