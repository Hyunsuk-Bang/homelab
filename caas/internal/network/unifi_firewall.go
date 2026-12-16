/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package network

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

// Tenant isolation on the UniFi *legacy* firewall, via the classic controller API
// (/proxy/network/api/s/<site>/rest/...). The Integration API only manages the
// zone-based firewall, which this site doesn't use.
//
// Model: shared address groups + a fixed set of shared rules. A tenant joins by having its
// node subnet (and LB range) added to the groups; it leaves by being removed. When the last
// tenant leaves, every caas rule and group is deleted, so nothing is left on the gateway.
//
//	LAN_IN    20000        accept  established/related                  (replies always pass)
//	LAN_IN    20001        accept  tenant-subnets -> tenant-lb           (inter-cluster calls)
//	LAN_IN    20010-20089  accept  tenant-subnets -> each AllowInternal target (CP VIPs:6443)
//	LAN_IN    20090        drop    tenant-subnets -> private (RFC1918)
//	LAN_LOCAL 20091        drop    tenant-subnets -> the gateway itself
//
// Everything else is the gateway's default accept: internal networks -> tenants (nodes and LB
// IPs, including the kubelet port Kamaji needs) and tenants -> internet.
//
// Known gap: a tenant's old LB range stays in the LB group if its loadBalancerRange is edited
// in place (the provider never sees the previous value); it is cleared at full teardown.

const (
	fwGroupSubnets = ownerPrefix + "-tenant-subnets"
	fwGroupLB      = ownerPrefix + "-tenant-lb"
	fwGroupPrivate = ownerPrefix + "-private"

	fwRuleEstablished = ownerPrefix + "-established"
	fwRuleAllowLB     = ownerPrefix + "-allow-tenant-lb"
	fwRuleAllowTo     = ownerPrefix + "-allow-to-" // + target
	fwRuleDropPrivate = ownerPrefix + "-drop-private"
	fwRuleDropGateway = ownerPrefix + "-drop-gateway"

	fwIdxEstablished = 20000
	fwIdxAllowLB     = 20001
	fwIdxAllowToMin  = 20010
	fwIdxAllowToMax  = 20089
	fwIdxDropPrivate = 20090
	fwIdxDropGateway = 20091

	rulesetLanIn    = "LAN_IN"
	rulesetLanLocal = "LAN_LOCAL"
)

var privateRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}

type fwGroup struct {
	ID        string   `json:"_id,omitempty"`
	Name      string   `json:"name"`
	GroupType string   `json:"group_type"`
	Members   []string `json:"group_members"`
}

// fwRule mirrors the classic API's firewallrule object; every field is sent on write.
type fwRule struct {
	ID                    string   `json:"_id,omitempty"`
	Name                  string   `json:"name"`
	Ruleset               string   `json:"ruleset"`
	RuleIndex             int      `json:"rule_index"`
	Action                string   `json:"action"`
	Enabled               bool     `json:"enabled"`
	Protocol              string   `json:"protocol"`
	ProtocolMatchExcepted bool     `json:"protocol_match_excepted"`
	Logging               bool     `json:"logging"`
	StateEstablished      bool     `json:"state_established"`
	StateInvalid          bool     `json:"state_invalid"`
	StateNew              bool     `json:"state_new"`
	StateRelated          bool     `json:"state_related"`
	IPSec                 string   `json:"ipsec"`
	SrcFirewallGroupIDs   []string `json:"src_firewallgroup_ids"`
	SrcMACAddress         string   `json:"src_mac_address"`
	SrcAddress            string   `json:"src_address"`
	SrcNetworkconfID      string   `json:"src_networkconf_id"`
	SrcNetworkconfType    string   `json:"src_networkconf_type"`
	DstFirewallGroupIDs   []string `json:"dst_firewallgroup_ids"`
	DstAddress            string   `json:"dst_address"`
	DstNetworkconfID      string   `json:"dst_networkconf_id"`
	DstNetworkconfType    string   `json:"dst_networkconf_type"`
	DstPort               string   `json:"dst_port"`
	ICMPTypename          string   `json:"icmp_typename"`
}

func ownedRule(name string) bool { return strings.HasPrefix(name, ownerPrefix+"-") }

func ownedGroup(name string) bool {
	return name == fwGroupSubnets || name == fwGroupLB || name == fwGroupPrivate
}

func baseRule(name, ruleset string, idx int, action string) fwRule {
	return fwRule{
		Name: name, Ruleset: ruleset, RuleIndex: idx, Action: action, Enabled: true,
		Protocol: "all", SrcNetworkconfType: "NETv4", DstNetworkconfType: "NETv4",
		SrcFirewallGroupIDs: []string{}, DstFirewallGroupIDs: []string{},
	}
}

// ensureFirewall adds the tenant to the shared groups and converges the shared rules. It
// writes nothing when everything already matches.
func (u *UnifiClient) ensureFirewall(ctx context.Context, spec Spec) (string, error) {
	u.fwMu.Lock()
	defer u.fwMu.Unlock()

	groups, err := u.listGroups(ctx)
	if err != nil {
		return "", err
	}
	private, err := u.ensureGroup(ctx, groups, fwGroupPrivate, privateRanges, true)
	if err != nil {
		return "", err
	}
	subnets, err := u.ensureGroup(ctx, groups, fwGroupSubnets, []string{spec.Subnet}, false)
	if err != nil {
		return "", err
	}
	lb := findGroup(groups, fwGroupLB)
	if spec.LoadBalancerRange != "" {
		if lb, err = u.ensureGroup(ctx, groups, fwGroupLB, []string{spec.LoadBalancerRange}, false); err != nil {
			return "", err
		}
	}

	rules, err := u.listRules(ctx)
	if err != nil {
		return "", err
	}
	src := []string{subnets.ID}

	established := baseRule(fwRuleEstablished, rulesetLanIn, fwIdxEstablished, "accept")
	established.StateEstablished, established.StateRelated = true, true
	want := []fwRule{established}

	if lb != nil {
		r := baseRule(fwRuleAllowLB, rulesetLanIn, fwIdxAllowLB, "accept")
		r.SrcFirewallGroupIDs, r.DstFirewallGroupIDs = src, []string{lb.ID}
		want = append(want, r)
	}

	// Allow-to rules are only ever added here (other tenants may need ones this spec lacks);
	// stale ones go at full teardown.
	used := map[int]bool{}
	for _, r := range rules {
		used[r.RuleIndex] = true
	}
	for _, t := range spec.Isolation.AllowInternal {
		r := baseRule(fwRuleAllowTo+targetKey(t), rulesetLanIn, 0, "accept")
		r.SrcFirewallGroupIDs, r.DstAddress = src, t.CIDR
		r.Protocol, r.DstPort = ruleProtocol(t), joinPorts(t.Ports)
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
				return "", fmt.Errorf("no free rule index in %d-%d for %s", fwIdxAllowToMin, fwIdxAllowToMax, r.Name)
			}
		}
		want = append(want, r)
	}

	drop := baseRule(fwRuleDropPrivate, rulesetLanIn, fwIdxDropPrivate, "drop")
	drop.SrcFirewallGroupIDs, drop.DstFirewallGroupIDs = src, []string{private.ID}
	gw := baseRule(fwRuleDropGateway, rulesetLanLocal, fwIdxDropGateway, "drop")
	gw.SrcFirewallGroupIDs = src
	want = append(want, drop, gw)

	for i := range want {
		if err := u.ensureRule(ctx, rules, want[i]); err != nil {
			return "", err
		}
	}
	return "firewall: isolated", nil
}

// removeFirewall drops the tenant from the shared groups; the last tenant out deletes every
// caas rule and group (rules first: they reference the groups).
func (u *UnifiClient) removeFirewall(ctx context.Context, spec Spec) error {
	u.fwMu.Lock()
	defer u.fwMu.Unlock()
	log := logf.FromContext(ctx)

	groups, err := u.listGroups(ctx)
	if err != nil {
		return err
	}
	subnets, lb := findGroup(groups, fwGroupSubnets), findGroup(groups, fwGroupLB)

	var restSubnets []string
	if subnets != nil {
		restSubnets = without(subnets.Members, spec.Subnet)
	}
	if len(restSubnets) == 0 {
		rules, err := u.listRules(ctx)
		if err != nil {
			return err
		}
		for _, r := range rules {
			if ownedRule(r.Name) {
				if err := u.deleteLegacy(ctx, "firewallrule", r.ID); err != nil {
					return err
				}
			}
		}
		for _, g := range groups {
			if ownedGroup(g.Name) {
				if err := u.deleteLegacy(ctx, "firewallgroup", g.ID); err != nil {
					return err
				}
			}
		}
		log.Info("unifi: last tenant removed, deleted caas firewall rules and groups")
		return nil
	}

	if lb != nil && spec.LoadBalancerRange != "" {
		switch rest := without(lb.Members, spec.LoadBalancerRange); {
		case len(rest) == 0:
			rules, err := u.listRules(ctx)
			if err != nil {
				return err
			}
			if r := findRule(rules, fwRuleAllowLB); r != nil {
				if err := u.deleteLegacy(ctx, "firewallrule", r.ID); err != nil {
					return err
				}
			}
			if err := u.deleteLegacy(ctx, "firewallgroup", lb.ID); err != nil {
				return err
			}
		case len(rest) != len(lb.Members):
			lb.Members = rest
			if err := u.putGroup(ctx, lb); err != nil {
				return err
			}
		}
	}
	if len(restSubnets) != len(subnets.Members) {
		subnets.Members = restSubnets
		if err := u.putGroup(ctx, subnets); err != nil {
			return err
		}
	}
	return nil
}

// ensureGroup makes sure the named group exists and contains members (exact=true: only them).
func (u *UnifiClient) ensureGroup(ctx context.Context, groups []fwGroup, name string, members []string, exact bool) (*fwGroup, error) {
	g := findGroup(groups, name)
	if g == nil {
		created := fwGroup{Name: name, GroupType: "address-group", Members: members}
		var out []fwGroup
		if err := u.legacy(ctx, http.MethodPost, "/rest/firewallgroup", created, &out); err != nil {
			return nil, fmt.Errorf("create group %s: %w", name, err)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("create group %s: empty response", name)
		}
		logf.FromContext(ctx).Info("unifi: created firewall group", "name", name, "members", members)
		return &out[0], nil
	}
	want := slices.Clone(g.Members)
	if exact {
		want = slices.Clone(members)
	} else {
		for _, m := range members {
			if !slices.Contains(want, m) {
				want = append(want, m)
			}
		}
	}
	if sameSet(g.Members, want) {
		return g, nil
	}
	g.Members = want
	return g, u.putGroup(ctx, g)
}

func (u *UnifiClient) putGroup(ctx context.Context, g *fwGroup) error {
	if err := u.legacy(ctx, http.MethodPut, "/rest/firewallgroup/"+url.PathEscape(g.ID), g, nil); err != nil {
		return fmt.Errorf("update group %s: %w", g.Name, err)
	}
	logf.FromContext(ctx).Info("unifi: updated firewall group", "name", g.Name, "members", g.Members)
	return nil
}

// ensureRule creates or updates the named rule. It refuses an index held by a rule caas
// doesn't own rather than reorder someone else's firewall.
func (u *UnifiClient) ensureRule(ctx context.Context, rules []fwRule, want fwRule) error {
	for _, r := range rules {
		if r.RuleIndex == want.RuleIndex && r.Ruleset == want.Ruleset && r.Name != want.Name && !ownedRule(r.Name) {
			return fmt.Errorf("rule index %d in %s is taken by unmanaged rule %q", want.RuleIndex, want.Ruleset, r.Name)
		}
	}
	cur := findRule(rules, want.Name)
	if cur == nil {
		if err := u.legacy(ctx, http.MethodPost, "/rest/firewallrule", want, nil); err != nil {
			return fmt.Errorf("create rule %s: %w", want.Name, err)
		}
		logf.FromContext(ctx).Info("unifi: created firewall rule", "name", want.Name, "ruleset", want.Ruleset, "index", want.RuleIndex)
		return nil
	}
	want.ID = cur.ID
	if sameRule(cur, &want) {
		return nil
	}
	if err := u.legacy(ctx, http.MethodPut, "/rest/firewallrule/"+url.PathEscape(cur.ID), want, nil); err != nil {
		return fmt.Errorf("update rule %s: %w", want.Name, err)
	}
	logf.FromContext(ctx).Info("unifi: updated firewall rule", "name", want.Name)
	return nil
}

func sameRule(a, b *fwRule) bool {
	return a.Ruleset == b.Ruleset && a.RuleIndex == b.RuleIndex && a.Action == b.Action &&
		a.Enabled == b.Enabled && a.Protocol == b.Protocol && a.ProtocolMatchExcepted == b.ProtocolMatchExcepted &&
		a.StateEstablished == b.StateEstablished && a.StateRelated == b.StateRelated &&
		a.StateNew == b.StateNew && a.StateInvalid == b.StateInvalid &&
		sameSet(a.SrcFirewallGroupIDs, b.SrcFirewallGroupIDs) && sameSet(a.DstFirewallGroupIDs, b.DstFirewallGroupIDs) &&
		a.SrcAddress == b.SrcAddress && a.DstAddress == b.DstAddress && a.DstPort == b.DstPort &&
		a.SrcNetworkconfID == b.SrcNetworkconfID && a.DstNetworkconfID == b.DstNetworkconfID
}

func (u *UnifiClient) listGroups(ctx context.Context) ([]fwGroup, error) {
	var out []fwGroup
	if err := u.legacy(ctx, http.MethodGet, "/rest/firewallgroup", nil, &out); err != nil {
		return nil, fmt.Errorf("list firewall groups: %w", err)
	}
	return out, nil
}

func (u *UnifiClient) listRules(ctx context.Context) ([]fwRule, error) {
	var out []fwRule
	if err := u.legacy(ctx, http.MethodGet, "/rest/firewallrule", nil, &out); err != nil {
		return nil, fmt.Errorf("list firewall rules: %w", err)
	}
	return out, nil
}

func (u *UnifiClient) deleteLegacy(ctx context.Context, kind, id string) error {
	err := u.legacy(ctx, http.MethodDelete, "/rest/"+kind+"/"+url.PathEscape(id), nil, nil)
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("delete %s %s: %w", kind, id, err)
	}
	logf.FromContext(ctx).Info("unifi: deleted "+kind, "id", id)
	return nil
}

type legacyEnvelope struct {
	Meta struct {
		RC  string `json:"rc"`
		Msg string `json:"msg"`
	} `json:"meta"`
	Data json.RawMessage `json:"data"`
}

// legacy calls the classic controller API; out receives the envelope's data array.
func (u *UnifiClient) legacy(ctx context.Context, method, path string, payload, out any) error {
	site, err := u.legacySite(ctx)
	if err != nil {
		return err
	}
	buf, err := u.do(ctx, method, "/proxy/network/api/s/"+url.PathEscape(site), path, payload)
	if err != nil {
		return err
	}
	var env legacyEnvelope
	if err := json.Unmarshal(buf, &env); err != nil {
		return fmt.Errorf("decode %s %s: %w", method, path, err)
	}
	if env.Meta.RC != "ok" {
		return fmt.Errorf("unifi %s %s: %s", method, path, orUnknown(env.Meta.Msg))
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("decode %s %s data: %w", method, path, err)
		}
	}
	return nil
}

func findGroup(groups []fwGroup, name string) *fwGroup {
	for i := range groups {
		if groups[i].Name == name {
			return &groups[i]
		}
	}
	return nil
}

func findRule(rules []fwRule, name string) *fwRule {
	for i := range rules {
		if rules[i].Name == name {
			return &rules[i]
		}
	}
	return nil
}

// targetKey names an allow-to rule, e.g. "172.17.0.0-16-tcp-6443".
func targetKey(t Target) string {
	k := strings.ReplaceAll(t.CIDR, "/", "-") + "-" + string(orAny(t.Protocol))
	if p := joinPorts(t.Ports); p != "" {
		k += "-" + strings.ReplaceAll(p, ",", "_")
	}
	return k
}

func ruleProtocol(t Target) string {
	switch t.Protocol {
	case ProtocolTCP:
		return "tcp"
	case ProtocolUDP:
		return "udp"
	}
	if len(t.Ports) > 0 {
		return "tcp_udp" // ports need a port-bearing protocol
	}
	return "all"
}

func orAny(p Protocol) Protocol {
	if p == "" {
		return ProtocolAny
	}
	return p
}

func joinPorts(ports []int) string {
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = fmt.Sprint(p)
	}
	return strings.Join(s, ",")
}

func without(list []string, drop string) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		if v != drop {
			out = append(out, v)
		}
	}
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, v := range a {
		if !slices.Contains(b, v) {
			return false
		}
	}
	return true
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown error"
	}
	return s
}
