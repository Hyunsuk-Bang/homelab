/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package network

import (
	"context"
	"fmt"
	"slices"
	"strings"

	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/hbang/caas/pkg/unifi"
)

const (
	fwGroupSubnets = ownerPrefix + "-tenant-subnets"
	fwGroupLB      = ownerPrefix + "-tenant-lb"
	fwGroupPrivate = ownerPrefix + "-private"

	fwRuleEstablished = ownerPrefix + "-established"
	fwRuleAllowLB     = ownerPrefix + "-allow-tenant-lb"
	fwRuleAllowTo     = ownerPrefix + "-allow-to-"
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

func ownedRule(name string) bool { return strings.HasPrefix(name, ownerPrefix+"-") }

func ownedGroup(name string) bool {
	return name == fwGroupSubnets || name == fwGroupLB || name == fwGroupPrivate
}

func baseRule(name, ruleset string, idx int, action string) unifi.FirewallRule {
	return unifi.FirewallRule{
		Name: name, Ruleset: ruleset, RuleIndex: idx, Action: action, Enabled: true,
		Protocol: "all", SrcNetworkconfType: "NETv4", DstNetworkconfType: "NETv4",
		SrcFirewallGroupIDs: []string{}, DstFirewallGroupIDs: []string{},
	}
}

func (u *Unifi) ensureFirewall(ctx context.Context, spec Spec) (string, error) {
	u.fwMu.Lock()
	defer u.fwMu.Unlock()

	fw, err := u.classic(ctx)
	if err != nil {
		return "", err
	}
	groups, err := listGroups(ctx, fw)
	if err != nil {
		return "", err
	}
	private, err := ensureGroup(ctx, fw, groups, fwGroupPrivate, privateRanges, true)
	if err != nil {
		return "", err
	}
	subnets, err := ensureGroup(ctx, fw, groups, fwGroupSubnets, []string{spec.Subnet}, false)
	if err != nil {
		return "", err
	}
	lb := findGroup(groups, fwGroupLB)
	if spec.LoadBalancerRange != "" {
		if lb, err = ensureGroup(ctx, fw, groups, fwGroupLB, []string{spec.LoadBalancerRange}, false); err != nil {
			return "", err
		}
	}

	rules, err := listRules(ctx, fw)
	if err != nil {
		return "", err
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
		if err := ensureRule(ctx, fw, rules, want[i]); err != nil {
			return "", err
		}
	}
	return "firewall: isolated", nil
}

func (u *Unifi) removeFirewall(ctx context.Context, spec Spec) error {
	u.fwMu.Lock()
	defer u.fwMu.Unlock()
	log := logf.FromContext(ctx)

	fw, err := u.classic(ctx)
	if err != nil {
		return err
	}
	groups, err := listGroups(ctx, fw)
	if err != nil {
		return err
	}
	subnets, lb := findGroup(groups, fwGroupSubnets), findGroup(groups, fwGroupLB)

	var restSubnets []string
	if subnets != nil {
		restSubnets = without(subnets.Members, spec.Subnet)
	}
	if len(restSubnets) == 0 {
		rules, err := listRules(ctx, fw)
		if err != nil {
			return err
		}
		for _, r := range rules {
			if ownedRule(r.Name) {
				if err := deleted(ctx, "firewall rule", r.ID, fw.FirewallRule(r.ID).Delete(ctx)); err != nil {
					return err
				}
			}
		}
		for _, g := range groups {
			if ownedGroup(g.Name) {
				if err := deleted(ctx, "firewall group", g.ID, fw.FirewallGroup(g.ID).Delete(ctx)); err != nil {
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
			rules, err := listRules(ctx, fw)
			if err != nil {
				return err
			}
			if r := findRule(rules, fwRuleAllowLB); r != nil {
				if err := deleted(ctx, "firewall rule", r.ID, fw.FirewallRule(r.ID).Delete(ctx)); err != nil {
					return err
				}
			}
			if err := deleted(ctx, "firewall group", lb.ID, fw.FirewallGroup(lb.ID).Delete(ctx)); err != nil {
				return err
			}
		case len(rest) != len(lb.Members):
			lb.Members = rest
			if err := putGroup(ctx, fw, lb); err != nil {
				return err
			}
		}
	}
	if len(restSubnets) != len(subnets.Members) {
		subnets.Members = restSubnets
		if err := putGroup(ctx, fw, subnets); err != nil {
			return err
		}
	}
	return nil
}

func ensureGroup(ctx context.Context, fw *unifi.ClassicClient, groups []unifi.FirewallGroup, name string,
	members []string, exact bool) (*unifi.FirewallGroup, error) {
	g := findGroup(groups, name)
	if g == nil {
		created, err := fw.CreateFirewallGroup(ctx, &unifi.FirewallGroup{Name: name, GroupType: "address-group", Members: members})
		if err != nil {
			return nil, fmt.Errorf("create group %s: %w", name, err)
		}
		logf.FromContext(ctx).Info("unifi: created firewall group", "name", name, "members", members)
		return created, nil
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
	return g, putGroup(ctx, fw, g)
}

func putGroup(ctx context.Context, fw *unifi.ClassicClient, g *unifi.FirewallGroup) error {
	if err := fw.FirewallGroup(g.ID).Update(ctx, g); err != nil {
		return fmt.Errorf("update group %s: %w", g.Name, err)
	}
	logf.FromContext(ctx).Info("unifi: updated firewall group", "name", g.Name, "members", g.Members)
	return nil
}

func ensureRule(ctx context.Context, fw *unifi.ClassicClient, rules []unifi.FirewallRule, want unifi.FirewallRule) error {
	for _, r := range rules {
		if r.RuleIndex == want.RuleIndex && r.Ruleset == want.Ruleset && r.Name != want.Name && !ownedRule(r.Name) {
			return fmt.Errorf("rule index %d in %s is taken by unmanaged rule %q", want.RuleIndex, want.Ruleset, r.Name)
		}
	}
	cur := findRule(rules, want.Name)
	if cur == nil {
		if _, err := fw.CreateFirewallRule(ctx, &want); err != nil {
			return fmt.Errorf("create rule %s: %w", want.Name, err)
		}
		logf.FromContext(ctx).Info("unifi: created firewall rule", "name", want.Name, "ruleset", want.Ruleset, "index", want.RuleIndex)
		return nil
	}
	want.ID = cur.ID
	if sameRule(cur, &want) {
		return nil
	}
	if err := fw.FirewallRule(cur.ID).Update(ctx, &want); err != nil {
		return fmt.Errorf("update rule %s: %w", want.Name, err)
	}
	logf.FromContext(ctx).Info("unifi: updated firewall rule", "name", want.Name)
	return nil
}

func sameRule(a, b *unifi.FirewallRule) bool {
	return a.Ruleset == b.Ruleset && a.RuleIndex == b.RuleIndex && a.Action == b.Action &&
		a.Enabled == b.Enabled && a.Protocol == b.Protocol && a.ProtocolMatchExcepted == b.ProtocolMatchExcepted &&
		a.StateEstablished == b.StateEstablished && a.StateRelated == b.StateRelated &&
		a.StateNew == b.StateNew && a.StateInvalid == b.StateInvalid &&
		sameSet(a.SrcFirewallGroupIDs, b.SrcFirewallGroupIDs) && sameSet(a.DstFirewallGroupIDs, b.DstFirewallGroupIDs) &&
		a.SrcAddress == b.SrcAddress && a.DstAddress == b.DstAddress && a.DstPort == b.DstPort &&
		a.SrcNetworkconfID == b.SrcNetworkconfID && a.DstNetworkconfID == b.DstNetworkconfID
}

func (u *Unifi) classic(ctx context.Context) (*unifi.ClassicClient, error) {
	site, err := u.legacySite(ctx)
	if err != nil {
		return nil, err
	}
	return u.api.Classic(site), nil
}

func listGroups(ctx context.Context, fw *unifi.ClassicClient) ([]unifi.FirewallGroup, error) {
	groups, err := fw.FirewallGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("list firewall groups: %w", err)
	}
	return groups, nil
}

func listRules(ctx context.Context, fw *unifi.ClassicClient) ([]unifi.FirewallRule, error) {
	rules, err := fw.FirewallRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("list firewall rules: %w", err)
	}
	return rules, nil
}

func deleted(ctx context.Context, kind, id string, err error) error {
	if err != nil && !unifi.IsNotFound(err) {
		return fmt.Errorf("delete %s %s: %w", kind, id, err)
	}
	logf.FromContext(ctx).Info("unifi: deleted "+kind, "id", id)
	return nil
}

func findGroup(groups []unifi.FirewallGroup, name string) *unifi.FirewallGroup {
	for i := range groups {
		if groups[i].Name == name {
			return &groups[i]
		}
	}
	return nil
}

func findRule(rules []unifi.FirewallRule, name string) *unifi.FirewallRule {
	for i := range rules {
		if rules[i].Name == name {
			return &rules[i]
		}
	}
	return nil
}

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
		return "tcp_udp"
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
