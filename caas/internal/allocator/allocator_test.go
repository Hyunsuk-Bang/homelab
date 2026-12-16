/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package allocator

import (
	"net/netip"
	"strings"
	"testing"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

func testConfig() Config {
	return Config{
		VLANStart: 30, VLANEnd: 33,
		NodeSupernet:  netip.MustParsePrefix("10.100.0.0/16"),
		SubnetPrefix:  24,
		GatewayOffset: 1,
		HostStart:     10, HostEnd: 199,
		LBStart: 200, LBEnd: 250,
		Pods: "10.244.0.0/16", Services: "10.96.0.0/16",
		DNS:                 []string{"1.1.1.1"},
		ControlPlaneVIPPool: "172.17.0.0/16",
	}
}

var ref = caasv1alpha1.ClusterReference{Namespace: "default", Name: "demo"}

func netOf(vlan int, subnet string) caasv1alpha1.TenantClusterNetwork {
	return caasv1alpha1.TenantClusterNetwork{Spec: caasv1alpha1.TenantClusterNetworkSpec{VLAN: vlan, NodeSubnet: subnet}}
}

func TestConfigValidate(t *testing.T) {
	if err := testConfig().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	bad := map[string]func(*Config){
		"vlan too high":        func(c *Config) { c.VLANEnd = 4010 },
		"supernet not network": func(c *Config) { c.NodeSupernet = netip.MustParsePrefix("10.100.1.0/16") },
		"prefix wider":         func(c *Config) { c.SubnetPrefix = 15 },
		"hosts don't fit":      func(c *Config) { c.HostEnd = 255 },
		"gateway in hosts":     func(c *Config) { c.GatewayOffset = 20 },
		"lb overlaps hosts":    func(c *Config) { c.LBStart = 150 },
		"lb doesn't fit":       func(c *Config) { c.LBEnd = 255 },
		"lb reversed":          func(c *Config) { c.LBStart, c.LBEnd = 250, 200 },
		"gateway in lb":        func(c *Config) { c.GatewayOffset = 220 },
		"overlaps pods":        func(c *Config) { c.NodeSupernet = netip.MustParsePrefix("10.0.0.0/8") },
	}
	for name, mut := range bad {
		c := testConfig()
		mut(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestAllocateFirstFree(t *testing.T) {
	spec, err := Allocate(testConfig(), ref, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if spec.VLAN != 30 || spec.NodeSubnet != "10.100.0.0/24" || spec.Gateway != "10.100.0.1" ||
		spec.HostRange.Start != "10.100.0.10" || spec.HostRange.End != "10.100.0.199" {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if lb := spec.LoadBalancerRange; lb == nil || lb.Start != "10.100.0.200" || lb.End != "10.100.0.250" {
		t.Fatalf("unexpected load balancer range: %+v", lb)
	}
	if spec.ClusterRef != ref || !spec.Isolation.AllowInternet || len(spec.Isolation.AllowInternal) != 2 {
		t.Fatalf("unexpected ref/isolation: %+v", spec)
	}
	if err := ValidateSpec(spec); err != nil {
		t.Fatalf("allocated spec invalid: %v", err)
	}
}

func TestAllocateIndependent(t *testing.T) {
	existing := []caasv1alpha1.TenantClusterNetwork{
		netOf(30, "10.100.5.0/24"),
		netOf(77, "10.100.0.0/24"),
		netOf(78, "10.100.1.0/25"), // partial overlap also excludes 10.100.1.0/24
	}
	spec, err := Allocate(testConfig(), ref, nil, existing)
	if err != nil {
		t.Fatal(err)
	}
	if spec.VLAN != 31 || spec.NodeSubnet != "10.100.2.0/24" {
		t.Fatalf("got vlan %d subnet %s, want 31 10.100.2.0/24", spec.VLAN, spec.NodeSubnet)
	}
}

func TestAllocateVLANAbove255(t *testing.T) {
	c := testConfig()
	c.VLANStart, c.VLANEnd = 300, 300
	spec, err := Allocate(c, ref, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if spec.VLAN != 300 || spec.NodeSubnet != "10.100.0.0/24" {
		t.Fatalf("unexpected spec %+v", spec)
	}
}

func TestAllocateExhausted(t *testing.T) {
	c := testConfig()
	c.VLANStart, c.VLANEnd = 30, 30
	if _, err := Allocate(c, ref, nil, []caasv1alpha1.TenantClusterNetwork{netOf(30, "10.100.9.0/24")}); err != ErrVLANExhausted {
		t.Errorf("want ErrVLANExhausted, got %v", err)
	}
	c = testConfig()
	c.NodeSupernet = netip.MustParsePrefix("10.100.0.0/24")
	if _, err := Allocate(c, ref, nil, []caasv1alpha1.TenantClusterNetwork{netOf(99, "10.100.0.0/24")}); err != ErrSubnetExhausted {
		t.Errorf("want ErrSubnetExhausted, got %v", err)
	}
}

func TestAllocatePinned(t *testing.T) {
	existing := []caasv1alpha1.TenantClusterNetwork{netOf(31, "10.100.0.0/24")}

	spec, err := Allocate(testConfig(), ref, &caasv1alpha1.NetworkPin{VLAN: 500, NodeSubnet: "10.30.0.0/24"}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if spec.VLAN != 500 || spec.NodeSubnet != "10.30.0.0/24" || spec.Gateway != "10.30.0.1" {
		t.Fatalf("unexpected spec %+v", spec)
	}

	spec, err = Allocate(testConfig(), ref, &caasv1alpha1.NetworkPin{VLAN: 40}, existing)
	if err != nil || spec.VLAN != 40 || spec.NodeSubnet != "10.100.1.0/24" {
		t.Fatalf("got %+v, %v", spec, err)
	}

	errs := map[string]*caasv1alpha1.NetworkPin{
		"already in use":   {VLAN: 31},
		"overlaps":         {NodeSubnet: "10.100.0.0/23"},
		"not a network":    {NodeSubnet: "10.30.0.5/24"},
		"reserved range":   {NodeSubnet: "10.244.1.0/24"},
		"does not fit":     {NodeSubnet: "10.30.0.0/28"},
		"not an IPv4 CIDR": {NodeSubnet: "nope"},
	}
	for want, pin := range errs {
		if _, err := Allocate(testConfig(), ref, pin, existing); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("pin %+v: want error containing %q, got %v", pin, want, err)
		}
	}
}

func TestFromLegacy(t *testing.T) {
	a := caasv1alpha1.Allocation{
		VLAN: 30, NodeSubnet: "10.30.0.0/24", Gateway: "10.30.0.1",
		HostRange: "10.30.0.10-10.30.0.250", PodCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/16",
	}
	spec, err := FromLegacy(testConfig(), ref, a)
	if err != nil {
		t.Fatal(err)
	}
	if spec.VLAN != 30 || spec.NodeSubnet != "10.30.0.0/24" || spec.HostRange.End != "10.30.0.250" || spec.Pods != "10.244.0.0/16" {
		t.Fatalf("unexpected spec %+v", spec)
	}
	if _, err := FromLegacy(testConfig(), ref, caasv1alpha1.Allocation{VLAN: 30}); err == nil {
		t.Error("incomplete legacy allocation accepted")
	}
}

func TestValidateSpec(t *testing.T) {
	good, _ := Allocate(testConfig(), ref, nil, nil)
	bad := map[string]func(*caasv1alpha1.TenantClusterNetworkSpec){
		"gateway outside":  func(s *caasv1alpha1.TenantClusterNetworkSpec) { s.Gateway = "10.1.0.1" },
		"gateway in hosts": func(s *caasv1alpha1.TenantClusterNetworkSpec) { s.Gateway = "10.100.0.20" },
		"reversed range":   func(s *caasv1alpha1.TenantClusterNetworkSpec) { s.HostRange.Start = "10.100.0.251" },
		"pods overlap":     func(s *caasv1alpha1.TenantClusterNetworkSpec) { s.Pods = "10.100.0.0/16" },
		"bad vlan":         func(s *caasv1alpha1.TenantClusterNetworkSpec) { s.VLAN = 1 },
		"lb overlaps hosts": func(s *caasv1alpha1.TenantClusterNetworkSpec) {
			s.LoadBalancerRange = &caasv1alpha1.IPRange{Start: "10.100.0.190", End: "10.100.0.250"}
		},
		"lb outside subnet": func(s *caasv1alpha1.TenantClusterNetworkSpec) {
			s.LoadBalancerRange = &caasv1alpha1.IPRange{Start: "10.100.1.200", End: "10.100.1.250"}
		},
		"lb reversed": func(s *caasv1alpha1.TenantClusterNetworkSpec) {
			s.LoadBalancerRange = &caasv1alpha1.IPRange{Start: "10.100.0.250", End: "10.100.0.200"}
		},
	}
	for name, mut := range bad {
		s := good
		mut(&s)
		if err := ValidateSpec(s); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestLoadBalancerDisabled(t *testing.T) {
	c := testConfig()
	c.LBStart, c.LBEnd = 0, 0
	c.HostEnd = 250
	if err := c.Validate(); err != nil {
		t.Fatalf("config without LB range rejected: %v", err)
	}
	spec, err := Allocate(c, ref, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if spec.LoadBalancerRange != nil {
		t.Fatalf("LB range set while disabled: %+v", spec.LoadBalancerRange)
	}
	if err := ValidateSpec(spec); err != nil {
		t.Fatalf("spec without LB range invalid: %v", err)
	}
}

func TestConflict(t *testing.T) {
	a := caasv1alpha1.TenantClusterNetworkSpec{VLAN: 30, NodeSubnet: "10.100.0.0/24"}
	if Conflict(a, caasv1alpha1.TenantClusterNetworkSpec{VLAN: 30, NodeSubnet: "10.100.9.0/24"}) == "" {
		t.Error("same vlan not flagged")
	}
	if Conflict(a, caasv1alpha1.TenantClusterNetworkSpec{VLAN: 31, NodeSubnet: "10.100.0.128/25"}) == "" {
		t.Error("overlapping subnet not flagged")
	}
	if c := Conflict(a, caasv1alpha1.TenantClusterNetworkSpec{VLAN: 31, NodeSubnet: "10.100.1.0/24"}); c != "" {
		t.Errorf("false conflict: %s", c)
	}
}
