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

func ownedName(name string) bool {
	return strings.HasPrefix(name, ownerPrefix) || strings.HasPrefix(name, legacyNamePrefix)
}

func (u *Unifi) EnsureNetwork(ctx context.Context, spec Spec) (Status, error) {
	log := logf.FromContext(ctx)
	if spec.VLAN < 2 || spec.VLAN > 4009 {
		return Status{}, fmt.Errorf("vlan %d out of range for UniFi (2-4009)", spec.VLAN)
	}
	_, ipnet, err := net.ParseCIDR(spec.Subnet)
	if err != nil {
		return Status{}, fmt.Errorf("invalid subnet %q: %w", spec.Subnet, err)
	}
	prefix, _ := ipnet.Mask.Size()
	if prefix < 8 || prefix > 30 {
		return Status{}, fmt.Errorf("subnet %q prefix /%d out of range for UniFi (8-30)", spec.Subnet, prefix)
	}
	desired := unifi.Network{
		Management: unifi.ManagementGateway,
		Name:       fmt.Sprintf("%s-vlan-%d", ownerPrefix, spec.VLAN),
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

	var st Status
	if existing == nil {
		created, err := site.CreateNetwork(ctx, &desired)
		if err != nil {
			return Status{}, fmt.Errorf("create network: %w", err)
		}
		log.Info("unifi: created network", "vlan", spec.VLAN, "name", desired.Name, "id", created.ID)
		st = Status{Ready: true, Message: "network created", ResourceRefs: map[string]string{"networkId": created.ID}}
	} else {
		// List entries are overviews without the configuration.
		cur, err := site.Network(existing.ID).Get(ctx)
		if err != nil {
			return Status{}, fmt.Errorf("get network %s: %w", existing.ID, err)
		}
		same := cur.Name == desired.Name && cur.Management == desired.Management && cur.Enabled == desired.Enabled &&
			cur.VlanID == desired.VlanID && cur.InternetAccessEnabled == desired.InternetAccessEnabled &&
			cur.IsolationEnabled == desired.IsolationEnabled && cur.CellularBackupEnabled == desired.CellularBackupEnabled &&
			cur.MdnsForwardingEnabled == desired.MdnsForwardingEnabled
		if c, w := cur.IPv4Configuration, desired.IPv4Configuration; c == nil || w == nil {
			same = same && c == w
		} else {
			same = same && c.HostIPAddress == w.HostIPAddress && c.PrefixLength == w.PrefixLength &&
				c.AutoScaleEnabled == w.AutoScaleEnabled && (c.DHCPConfiguration == nil) == (w.DHCPConfiguration == nil)
		}
		if !same {
			if _, err := site.Network(existing.ID).Update(ctx, &desired); err != nil {
				return Status{}, fmt.Errorf("update network: %w", err)
			}
			log.Info("unifi: updated network", "vlan", spec.VLAN, "name", desired.Name, "id", existing.ID)
		}
		st = Status{Ready: true, Message: "network present", ResourceRefs: map[string]string{"networkId": existing.ID}}
	}
	if !u.cfg.Firewall {
		st.Message += " (firewall disabled)"
		return st, nil
	}

	fail := func(err error) (Status, error) {
		return Status{ResourceRefs: st.ResourceRefs}, fmt.Errorf("firewall: %w", err)
	}
	u.fwMu.Lock()
	defer u.fwMu.Unlock()
	fw, err := u.classic(ctx)
	if err != nil {
		return fail(err)
	}
	groups, err := listGroups(ctx, fw)
	if err != nil {
		return fail(err)
	}
	private, err := ensureGroup(ctx, fw, groups, fwGroupPrivate, privateRanges, true)
	if err != nil {
		return fail(err)
	}
	subnets, err := ensureGroup(ctx, fw, groups, fwGroupSubnets, []string{spec.Subnet}, false)
	if err != nil {
		return fail(err)
	}
	lb := findGroup(groups, fwGroupLB)
	if spec.LoadBalancerRange != "" {
		if lb, err = ensureGroup(ctx, fw, groups, fwGroupLB, []string{spec.LoadBalancerRange}, false); err != nil {
			return fail(err)
		}
	}
	rules, err := listRules(ctx, fw)
	if err != nil {
		return fail(err)
	}
	src := []string{subnets.ID}

	established := baseRule(fwRuleEstablished, rulesetLanIn, fwIdxEstablished, "accept")
	established.StateEstablished, established.StateRelated = true, true
	want := []unifi.FirewallRule{established}
	if lb != nil {
		r := baseRule(fwRuleAllowLB, rulesetLanIn, fwIdxAllowLB, "accept")
		r.SrcFirewallGroupIDs, r.DstFirewallGroupIDs = src, []string{lb.ID}
		want = append(want, r)
	}
	used := map[int]bool{}
	for _, r := range rules {
		used[r.RuleIndex] = true
	}
	for _, t := range spec.Isolation.AllowInternal {
		portList := make([]string, len(t.Ports))
		for i, p := range t.Ports {
			portList[i] = fmt.Sprint(p)
		}
		ports := strings.Join(portList, ",")
		proto := t.Protocol
		if proto == "" {
			proto = ProtocolAny
		}
		key := strings.ReplaceAll(t.CIDR, "/", "-") + "-" + string(proto)
		if ports != "" {
			key += "-" + strings.ReplaceAll(ports, ",", "_")
		}
		r := baseRule(fwRuleAllowTo+key, rulesetLanIn, 0, "accept")
		r.SrcFirewallGroupIDs, r.DstAddress, r.DstPort = src, t.CIDR, ports
		switch {
		case t.Protocol == ProtocolTCP:
			r.Protocol = "tcp"
		case t.Protocol == ProtocolUDP:
			r.Protocol = "udp"
		case len(t.Ports) > 0:
			r.Protocol = "tcp_udp"
		}
		if cur := findRule(rules, r.Name); cur != nil {
			r.RuleIndex = cur.RuleIndex
		} else {
			for i := fwIdxAllowToMin; i <= fwIdxAllowToMax; i++ {
				if !used[i] {
					r.RuleIndex, used[i] = i, true
					break
				}
			}
			if r.RuleIndex == 0 {
				return fail(fmt.Errorf("no free rule index in %d-%d for %s", fwIdxAllowToMin, fwIdxAllowToMax, r.Name))
			}
		}
		want = append(want, r)
	}
	drop := baseRule(fwRuleDropPrivate, rulesetLanIn, fwIdxDropPrivate, "drop")
	drop.SrcFirewallGroupIDs, drop.DstFirewallGroupIDs = src, []string{private.ID}
	gw := baseRule(fwRuleDropGateway, rulesetLanLocal, fwIdxDropGateway, "drop")
	gw.SrcFirewallGroupIDs = src
	want = append(want, drop, gw)

	for _, w := range want {
		for _, r := range rules {
			if r.RuleIndex == w.RuleIndex && r.Ruleset == w.Ruleset && r.Name != w.Name && !ownedRule(r.Name) {
				return fail(fmt.Errorf("rule index %d in %s is taken by unmanaged rule %q", w.RuleIndex, w.Ruleset, r.Name))
			}
		}
		cur := findRule(rules, w.Name)
		if cur == nil {
			if _, err := fw.CreateFirewallRule(ctx, &w); err != nil {
				return fail(fmt.Errorf("create rule %s: %w", w.Name, err))
			}
			log.Info("unifi: created firewall rule", "name", w.Name, "ruleset", w.Ruleset, "index", w.RuleIndex)
			continue
		}
		w.ID = cur.ID
		if cur.Ruleset == w.Ruleset && cur.RuleIndex == w.RuleIndex && cur.Action == w.Action &&
			cur.Enabled == w.Enabled && cur.Protocol == w.Protocol && cur.ProtocolMatchExcepted == w.ProtocolMatchExcepted &&
			cur.StateEstablished == w.StateEstablished && cur.StateRelated == w.StateRelated &&
			cur.StateNew == w.StateNew && cur.StateInvalid == w.StateInvalid &&
			sameSet(cur.SrcFirewallGroupIDs, w.SrcFirewallGroupIDs) && sameSet(cur.DstFirewallGroupIDs, w.DstFirewallGroupIDs) &&
			cur.SrcAddress == w.SrcAddress && cur.DstAddress == w.DstAddress && cur.DstPort == w.DstPort &&
			cur.SrcNetworkconfID == w.SrcNetworkconfID && cur.DstNetworkconfID == w.DstNetworkconfID {
			continue
		}
		if err := fw.FirewallRule(cur.ID).Update(ctx, &w); err != nil {
			return fail(fmt.Errorf("update rule %s: %w", w.Name, err))
		}
		log.Info("unifi: updated firewall rule", "name", w.Name)
	}
	st.Message += "; firewall: isolated"
	return st, nil
}

func (u *Unifi) DeleteNetwork(ctx context.Context, spec Spec) error {
	log := logf.FromContext(ctx)
	if u.cfg.Firewall {
		fail := func(err error) error { return fmt.Errorf("firewall: %w", err) }
		u.fwMu.Lock()
		defer u.fwMu.Unlock()
		fw, err := u.classic(ctx)
		if err != nil {
			return fail(err)
		}
		groups, err := listGroups(ctx, fw)
		if err != nil {
			return fail(err)
		}
		subnets, lb := findGroup(groups, fwGroupSubnets), findGroup(groups, fwGroupLB)
		var restSubnets []string
		if subnets != nil {
			restSubnets = without(subnets.Members, spec.Subnet)
		}
		if len(restSubnets) == 0 {
			rules, err := listRules(ctx, fw)
			if err != nil {
				return fail(err)
			}
			for _, r := range rules {
				if ownedRule(r.Name) {
					if err := deleted(ctx, "firewall rule", r.ID, fw.FirewallRule(r.ID).Delete(ctx)); err != nil {
						return fail(err)
					}
				}
			}
			for _, g := range groups {
				if ownedGroup(g.Name) {
					if err := deleted(ctx, "firewall group", g.ID, fw.FirewallGroup(g.ID).Delete(ctx)); err != nil {
						return fail(err)
					}
				}
			}
			log.Info("unifi: last tenant removed, deleted caas firewall rules and groups")
		} else {
			if lb != nil && spec.LoadBalancerRange != "" {
				switch rest := without(lb.Members, spec.LoadBalancerRange); {
				case len(rest) == 0:
					rules, err := listRules(ctx, fw)
					if err != nil {
						return fail(err)
					}
					if r := findRule(rules, fwRuleAllowLB); r != nil {
						if err := deleted(ctx, "firewall rule", r.ID, fw.FirewallRule(r.ID).Delete(ctx)); err != nil {
							return fail(err)
						}
					}
					if err := deleted(ctx, "firewall group", lb.ID, fw.FirewallGroup(lb.ID).Delete(ctx)); err != nil {
						return fail(err)
					}
				case len(rest) != len(lb.Members):
					lb.Members = rest
					if err := putGroup(ctx, fw, lb); err != nil {
						return fail(err)
					}
				}
			}
			if len(restSubnets) != len(subnets.Members) {
				subnets.Members = restSubnets
				if err := putGroup(ctx, fw, subnets); err != nil {
					return fail(err)
				}
			}
		}
	}

	siteID, err := u.site(ctx)
	if err != nil {
		return err
	}
	site := u.api.Site(siteID)
	existing, err := u.findByVLAN(ctx, site, spec.Ref.VLAN)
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
	log.Info("unifi: deleted network", "vlan", spec.Ref.VLAN, "name", existing.Name, "id", existing.ID)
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
