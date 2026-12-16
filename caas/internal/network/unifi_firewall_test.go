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
	"slices"
	"strings"
	"testing"
)

// serveLegacy emulates the classic API's firewallgroup / firewallrule collections.
func (f *fakeUnifi) serveLegacy(w http.ResponseWriter, r *http.Request, path string) {
	kind, id, _ := strings.Cut(path, "/")
	reply := func(data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"meta": map[string]string{"rc": "ok"}, "data": data})
	}
	fail := func(msg string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"meta": map[string]string{"rc": "error", "msg": msg}, "data": []any{}})
	}
	switch kind {
	case "firewallgroup":
		switch {
		case r.Method == http.MethodGet && id == "":
			out := []fwGroup{}
			for _, g := range f.groups {
				out = append(out, *g)
			}
			reply(out)
		case r.Method == http.MethodPost:
			var g fwGroup
			_ = json.NewDecoder(r.Body).Decode(&g)
			if len(g.Members) == 0 {
				fail("api.err.FirewallGroupEmpty")
				return
			}
			f.nextID++
			g.ID = fmt.Sprintf("g%d", f.nextID)
			f.groups[g.ID] = &g
			reply([]fwGroup{g})
		case r.Method == http.MethodPut:
			var g fwGroup
			_ = json.NewDecoder(r.Body).Decode(&g)
			if _, ok := f.groups[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if len(g.Members) == 0 {
				fail("api.err.FirewallGroupEmpty")
				return
			}
			g.ID = id
			f.groups[id] = &g
			reply([]fwGroup{g})
		case r.Method == http.MethodDelete:
			for _, rule := range f.rules {
				if slices.Contains(rule.SrcFirewallGroupIDs, id) || slices.Contains(rule.DstFirewallGroupIDs, id) {
					fail("api.err.FirewallGroupInUse")
					return
				}
			}
			delete(f.groups, id)
			reply([]any{})
		}
	case "firewallrule":
		switch {
		case r.Method == http.MethodGet && id == "":
			out := []fwRule{}
			for _, rule := range f.rules {
				out = append(out, *rule)
			}
			reply(out)
		case r.Method == http.MethodPost || r.Method == http.MethodPut:
			var rule fwRule
			_ = json.NewDecoder(r.Body).Decode(&rule)
			if rule.RuleIndex < 20000 || (rule.RuleIndex > 23999 && rule.RuleIndex < 40000) {
				fail("api.err.FirewallRuleIndexOutOfRange")
				return
			}
			for _, g := range append(slices.Clone(rule.SrcFirewallGroupIDs), rule.DstFirewallGroupIDs...) {
				if _, ok := f.groups[g]; !ok {
					fail("api.err.FirewallGroupNotFound")
					return
				}
			}
			if r.Method == http.MethodPost {
				f.nextID++
				id = fmt.Sprintf("r%d", f.nextID)
			} else if _, ok := f.rules[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			rule.ID = id
			f.rules[id] = &rule
			reply([]fwRule{rule})
		case r.Method == http.MethodDelete:
			delete(f.rules, id)
			reply([]any{})
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func fwClient(t *testing.T, f *fakeUnifi) *UnifiClient {
	u := client(t, f, "default")
	u.cfg.Firewall = true
	return u
}

func tenant(vlan int, lb string) Spec {
	return Spec{
		Ref:               Ref{ClusterID: fmt.Sprintf("ns/c%d", vlan), VLAN: vlan},
		Subnet:            fmt.Sprintf("10.100.%d.0/24", vlan),
		Gateway:           fmt.Sprintf("10.100.%d.1", vlan),
		LoadBalancerRange: lb,
		Isolation: Isolation{AllowInternet: true, AllowInternal: []Target{
			{CIDR: "172.17.0.0/16", Protocol: ProtocolTCP, Ports: []int{6443}},
		}},
	}
}

func (f *fakeUnifi) group(name string) *fwGroup {
	for _, g := range f.groups {
		if g.Name == name {
			return g
		}
	}
	return nil
}

func (f *fakeUnifi) rule(name string) *fwRule {
	for _, r := range f.rules {
		if r.Name == name {
			return r
		}
	}
	return nil
}

func TestFirewallEnsureTwoTenants(t *testing.T) {
	f := newFake()
	u := fwClient(t, f)
	ctx := context.Background()

	a, b := tenant(30, "10.100.30.200-10.100.30.250"), tenant(31, "10.100.31.200-10.100.31.250")
	st, err := u.EnsureNetwork(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.Message, "isolated") {
		t.Errorf("message = %q", st.Message)
	}
	if _, err := u.EnsureNetwork(ctx, b); err != nil {
		t.Fatal(err)
	}

	subnets, lb, private := f.group(fwGroupSubnets), f.group(fwGroupLB), f.group(fwGroupPrivate)
	if subnets == nil || !sameSet(subnets.Members, []string{a.Subnet, b.Subnet}) {
		t.Fatalf("subnets group = %+v", subnets)
	}
	if lb == nil || !sameSet(lb.Members, []string{a.LoadBalancerRange, b.LoadBalancerRange}) {
		t.Fatalf("lb group = %+v", lb)
	}
	if private == nil || !sameSet(private.Members, privateRanges) {
		t.Fatalf("private group = %+v", private)
	}

	want := map[string]struct {
		ruleset, action string
		idx             int
	}{
		fwRuleEstablished:                        {rulesetLanIn, "accept", 20000},
		fwRuleAllowLB:                            {rulesetLanIn, "accept", 20001},
		fwRuleAllowTo + "172.17.0.0-16-tcp-6443": {rulesetLanIn, "accept", 20010},
		fwRuleDropPrivate:                        {rulesetLanIn, "drop", 20090},
		fwRuleDropGateway:                        {rulesetLanLocal, "drop", 20091},
	}
	if len(f.rules) != len(want) {
		t.Fatalf("got %d rules, want %d", len(f.rules), len(want))
	}
	for name, w := range want {
		r := f.rule(name)
		if r == nil || r.Ruleset != w.ruleset || r.Action != w.action || r.RuleIndex != w.idx || !r.Enabled {
			t.Errorf("rule %s = %+v, want %+v", name, r, w)
		}
	}
	if r := f.rule(fwRuleEstablished); !r.StateEstablished || !r.StateRelated || len(r.SrcFirewallGroupIDs) != 0 {
		t.Errorf("established rule = %+v", r)
	}
	cp := f.rule(fwRuleAllowTo + "172.17.0.0-16-tcp-6443")
	if cp.DstAddress != "172.17.0.0/16" || cp.Protocol != "tcp" || cp.DstPort != "6443" || cp.SrcFirewallGroupIDs[0] != subnets.ID {
		t.Errorf("control-plane rule = %+v", cp)
	}
	if d := f.rule(fwRuleDropPrivate); d.SrcFirewallGroupIDs[0] != subnets.ID || d.DstFirewallGroupIDs[0] != private.ID {
		t.Errorf("drop rule = %+v", d)
	}
	if l := f.rule(fwRuleAllowLB); l.DstFirewallGroupIDs[0] != lb.ID {
		t.Errorf("allow-lb rule = %+v", l)
	}

	f.calls = nil
	for _, s := range []Spec{a, b} {
		if _, err := u.EnsureNetwork(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET") {
			t.Fatalf("converged reconcile wrote: %v", f.calls)
		}
	}
}

func TestFirewallRepairsDrift(t *testing.T) {
	f := newFake()
	u := fwClient(t, f)
	ctx := context.Background()
	if _, err := u.EnsureNetwork(ctx, tenant(30, "")); err != nil {
		t.Fatal(err)
	}
	f.rule(fwRuleDropPrivate).Enabled = false
	if _, err := u.EnsureNetwork(ctx, tenant(30, "")); err != nil {
		t.Fatal(err)
	}
	if !f.rule(fwRuleDropPrivate).Enabled {
		t.Fatal("disabled drop rule not re-enabled")
	}
	if f.group(fwGroupLB) != nil || f.rule(fwRuleAllowLB) != nil {
		t.Fatal("LB group/rule created although no tenant has an LB range")
	}
}

func TestFirewallRefusesUnmanagedIndex(t *testing.T) {
	f := newFake()
	f.rules["x"] = &fwRule{ID: "x", Name: "my rule", Ruleset: rulesetLanIn, RuleIndex: fwIdxDropPrivate}
	u := fwClient(t, f)
	_, err := u.EnsureNetwork(context.Background(), tenant(30, ""))
	if err == nil || !strings.Contains(err.Error(), "unmanaged rule") {
		t.Fatalf("expected unmanaged-index error, got %v", err)
	}
	if f.rules["x"].Name != "my rule" {
		t.Fatal("unmanaged rule modified")
	}
}

func TestFirewallRemoveTenants(t *testing.T) {
	f := newFake()
	f.groups["mine"] = &fwGroup{ID: "mine", Name: "user group", GroupType: "address-group", Members: []string{"192.168.0.5"}}
	f.rules["user"] = &fwRule{ID: "user", Name: "user rule", Ruleset: rulesetLanIn, RuleIndex: 20500}
	u := fwClient(t, f)
	ctx := context.Background()

	a, b := tenant(30, "10.100.30.200-10.100.30.250"), tenant(31, "")
	for _, s := range []Spec{a, b} {
		if _, err := u.EnsureNetwork(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	// a held the only LB range: its rule and group go, the rest stays.
	if err := u.DeleteNetwork(ctx, a); err != nil {
		t.Fatal(err)
	}
	if g := f.group(fwGroupSubnets); g == nil || !sameSet(g.Members, []string{b.Subnet}) {
		t.Fatalf("subnets after removing a = %+v", g)
	}
	if f.group(fwGroupLB) != nil || f.rule(fwRuleAllowLB) != nil {
		t.Fatal("empty LB group / its rule not removed")
	}
	if f.rule(fwRuleDropPrivate) == nil {
		t.Fatal("shared rules removed while a tenant remains")
	}

	// Last tenant out: nothing caas-owned remains; user objects untouched.
	if err := u.DeleteNetwork(ctx, b); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.rules {
		if ownedRule(r.Name) {
			t.Errorf("leftover rule %s", r.Name)
		}
	}
	for _, g := range f.groups {
		if ownedGroup(g.Name) {
			t.Errorf("leftover group %s", g.Name)
		}
	}
	if f.rules["user"] == nil || f.groups["mine"] == nil {
		t.Fatal("user firewall objects deleted")
	}
	if err := u.DeleteNetwork(ctx, b); err != nil {
		t.Fatalf("repeat delete: %v", err)
	}
}

func TestFirewallDisabled(t *testing.T) {
	f := newFake()
	u := client(t, f, "default")
	st, err := u.EnsureNetwork(context.Background(), tenant(30, ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.groups)+len(f.rules) != 0 || !strings.Contains(st.Message, "firewall disabled") {
		t.Fatalf("firewall touched while disabled: %d groups, %d rules, %q", len(f.groups), len(f.rules), st.Message)
	}
}
