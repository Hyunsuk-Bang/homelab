/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package network

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/hbang/caas/pkg/unifi"
)

type UnifiConfig struct {
	URL    string
	APIKey string

	Site               string
	InsecureSkipVerify bool

	Firewall bool
}

type Unifi struct {
	cfg UnifiConfig
	api *unifi.UnifiClient

	siteMu   sync.Mutex
	siteID   string
	siteName string

	fwMu sync.Mutex
}

func NewUnifi(cfg UnifiConfig) *Unifi {
	hc := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify}, //nolint:gosec // homelab self-signed
		},
	}
	return &Unifi{cfg: cfg, api: unifi.New(cfg.URL, cfg.APIKey, unifi.WithHTTPClient(hc))}
}

func (u *Unifi) Name() string { return "unifi" }

const (
	ownerPrefix      = "caas-hbang"
	legacyNamePrefix = "caas-vlan-"
)

func networkName(vlan int) string { return fmt.Sprintf("%s-vlan-%d", ownerPrefix, vlan) }

func ownedName(name string) bool {
	return strings.HasPrefix(name, ownerPrefix) || strings.HasPrefix(name, legacyNamePrefix)
}

func (u *Unifi) EnsureNetwork(ctx context.Context, spec Spec) (Status, error) {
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

func (u *Unifi) ensureVLAN(ctx context.Context, spec Spec) (Status, error) {
	log := logf.FromContext(ctx)
	if spec.VLAN < 2 || spec.VLAN > 4009 {
		return Status{}, fmt.Errorf("vlan %d out of range for UniFi (2-4009)", spec.VLAN)
	}
	prefix, err := prefixOf(spec.Subnet)
	if err != nil {
		return Status{}, err
	}
	desired := unifi.Network{
		Management: unifi.ManagementGateway,
		Name:       networkName(spec.VLAN),
		Enabled:    true,
		VlanID:     spec.VLAN,
		IPv4Configuration: &unifi.IPv4Configuration{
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
	site := u.api.Site(siteID)
	existing, err := u.findByVLAN(ctx, site, spec.VLAN)
	if err != nil {
		return Status{}, err
	}
	if existing != nil && !ownedName(existing.Name) {
		return Status{}, fmt.Errorf("VLAN %d already used by unmanaged UniFi network %q", spec.VLAN, existing.Name)
	}

	if existing == nil {
		created, err := site.CreateNetwork(ctx, &desired)
		if err != nil {
			return Status{}, fmt.Errorf("create network: %w", err)
		}
		log.Info("unifi: created network", "vlan", spec.VLAN, "name", desired.Name, "id", created.ID)
		return Status{Ready: true, Message: "network created", ResourceRefs: map[string]string{"networkId": created.ID}}, nil
	}

	// List entries are overviews without the configuration.
	current, err := site.Network(existing.ID).Get(ctx)
	if err != nil {
		return Status{}, fmt.Errorf("get network %s: %w", existing.ID, err)
	}
	if !matches(current, &desired) {
		if _, err := site.Network(existing.ID).Update(ctx, &desired); err != nil {
			return Status{}, fmt.Errorf("update network: %w", err)
		}
		log.Info("unifi: updated network", "vlan", spec.VLAN, "name", desired.Name, "id", existing.ID)
	}
	return Status{Ready: true, Message: "network present", ResourceRefs: map[string]string{"networkId": existing.ID}}, nil
}

func matches(cur, want *unifi.Network) bool {
	if cur.Name != want.Name || cur.Management != want.Management || cur.Enabled != want.Enabled ||
		cur.VlanID != want.VlanID || cur.InternetAccessEnabled != want.InternetAccessEnabled ||
		cur.IsolationEnabled != want.IsolationEnabled || cur.CellularBackupEnabled != want.CellularBackupEnabled ||
		cur.MdnsForwardingEnabled != want.MdnsForwardingEnabled {
		return false
	}
	c, w := cur.IPv4Configuration, want.IPv4Configuration
	if c == nil || w == nil {
		return c == w
	}
	return c.HostIPAddress == w.HostIPAddress && c.PrefixLength == w.PrefixLength &&
		c.AutoScaleEnabled == w.AutoScaleEnabled && (c.DHCPConfiguration == nil) == (w.DHCPConfiguration == nil)
}

func (u *Unifi) DeleteNetwork(ctx context.Context, spec Spec) error {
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
	site := u.api.Site(siteID)
	existing, err := u.findByVLAN(ctx, site, ref.VLAN)
	if err != nil {
		return err
	}
	if existing == nil || !ownedName(existing.Name) {
		return nil
	}
	err = site.Network(existing.ID).Delete(ctx, unifi.DeleteNetworkOptions{})
	if err != nil && !unifi.IsNotFound(err) {
		return fmt.Errorf("delete network: %w", err)
	}
	logf.FromContext(ctx).Info("unifi: deleted network", "vlan", ref.VLAN, "name", existing.Name, "id", existing.ID)
	return nil
}

func (u *Unifi) findByVLAN(ctx context.Context, site *unifi.SiteClient, vlan int) (*unifi.Network, error) {
	nets, err := unifi.Collect(ctx, site.Networks)
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	for i := range nets {
		n := &nets[i]
		if n.Default || !n.UserDefined() {
			continue
		}
		if n.VlanID == vlan {
			return n, nil
		}
	}
	return nil, nil
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (u *Unifi) site(ctx context.Context) (string, error) {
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

func (u *Unifi) legacySite(ctx context.Context) (string, error) {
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

func (u *Unifi) resolveSiteLocked(ctx context.Context, ref string) (string, error) {
	sites, err := unifi.Collect(ctx, u.api.Sites)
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
