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

func (u *Unifi) classic(ctx context.Context) (*unifi.ClassicClient, error) {
	u.siteMu.Lock()
	defer u.siteMu.Unlock()
	if u.siteName == "" {
		ref := u.cfg.Site
		if ref == "" {
			ref = "default"
		}
		if _, err := u.resolveSiteLocked(ctx, ref); err != nil {
			return nil, err
		}
	}
	return u.api.Classic(u.siteName), nil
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
