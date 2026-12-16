/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

// Package allocator picks a free VLAN and, independently, a free node subnet for a new
// tenant. "Used" is whatever the existing TenantClusterNetworks claim.
package allocator

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

var (
	ErrVLANExhausted   = errors.New("no free VLAN in the configured range")
	ErrSubnetExhausted = errors.New("no free node subnet in the configured supernet")
)

type Config struct {
	VLANStart, VLANEnd int
	NodeSupernet       netip.Prefix
	SubnetPrefix       int
	// Gateway and host range are offsets from the subnet base address.
	GatewayOffset      int
	HostStart, HostEnd int
	// LBStart/LBEnd bound the LoadBalancer IP range; both zero disables it.
	LBStart, LBEnd      int
	Pods, Services      string
	DNS                 []string
	ControlPlaneVIPPool string
}

func (c Config) Validate() error {
	if c.VLANStart < 2 || c.VLANEnd > 4009 || c.VLANStart > c.VLANEnd {
		return fmt.Errorf("vlan range %d-%d invalid (must be within 2-4009)", c.VLANStart, c.VLANEnd)
	}
	if !c.NodeSupernet.IsValid() || !c.NodeSupernet.Addr().Is4() {
		return fmt.Errorf("node supernet must be an IPv4 CIDR")
	}
	if c.NodeSupernet.Masked() != c.NodeSupernet {
		return fmt.Errorf("node supernet %s is not a network address (did you mean %s?)", c.NodeSupernet, c.NodeSupernet.Masked())
	}
	if c.SubnetPrefix < c.NodeSupernet.Bits() || c.SubnetPrefix > 29 {
		return fmt.Errorf("subnet prefix /%d must be between /%d and /29", c.SubnetPrefix, c.NodeSupernet.Bits())
	}
	if err := c.checkOffsets(c.SubnetPrefix); err != nil {
		return err
	}
	for _, s := range c.reserved() {
		if _, err := netip.ParsePrefix(s); err != nil {
			return fmt.Errorf("invalid CIDR %q: %w", s, err)
		}
	}
	for _, r := range c.reservedPrefixes() {
		if r.Overlaps(c.NodeSupernet) {
			return fmt.Errorf("node supernet %s overlaps reserved range %s", c.NodeSupernet, r)
		}
	}
	return nil
}

func (c Config) checkOffsets(prefix int) error {
	size := 1 << (32 - prefix)
	last := size - 2
	if c.GatewayOffset < 1 || c.GatewayOffset > last {
		return fmt.Errorf("gateway offset %d does not fit a /%d", c.GatewayOffset, prefix)
	}
	if c.HostStart < 1 || c.HostEnd > last || c.HostStart > c.HostEnd {
		return fmt.Errorf("host range %d-%d does not fit a /%d (max offset %d)", c.HostStart, c.HostEnd, prefix, last)
	}
	if c.GatewayOffset >= c.HostStart && c.GatewayOffset <= c.HostEnd {
		return fmt.Errorf("gateway offset %d lies inside host range %d-%d", c.GatewayOffset, c.HostStart, c.HostEnd)
	}
	if !c.lbEnabled() {
		return nil
	}
	if c.LBStart < 1 || c.LBEnd > last || c.LBStart > c.LBEnd {
		return fmt.Errorf("load balancer range %d-%d does not fit a /%d (max offset %d)", c.LBStart, c.LBEnd, prefix, last)
	}
	if c.LBStart <= c.HostEnd && c.HostStart <= c.LBEnd {
		return fmt.Errorf("load balancer range %d-%d overlaps host range %d-%d", c.LBStart, c.LBEnd, c.HostStart, c.HostEnd)
	}
	if c.GatewayOffset >= c.LBStart && c.GatewayOffset <= c.LBEnd {
		return fmt.Errorf("gateway offset %d lies inside load balancer range %d-%d", c.GatewayOffset, c.LBStart, c.LBEnd)
	}
	return nil
}

func (c Config) lbEnabled() bool { return c.LBStart != 0 || c.LBEnd != 0 }

func (c Config) reserved() []string {
	var out []string
	for _, s := range []string{c.Pods, c.Services, c.ControlPlaneVIPPool} {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c Config) reservedPrefixes() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range c.reserved() {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

// Allocate validates pinned values (pin may be nil) and allocates the rest. Pins may lie
// outside the configured ranges.
func Allocate(cfg Config, ref caasv1alpha1.ClusterReference, pin *caasv1alpha1.NetworkPin, existing []caasv1alpha1.TenantClusterNetwork) (caasv1alpha1.TenantClusterNetworkSpec, error) {
	usedVLAN := map[int]bool{}
	var usedNets []netip.Prefix
	for i := range existing {
		usedVLAN[existing[i].Spec.VLAN] = true
		if p, err := netip.ParsePrefix(existing[i].Spec.NodeSubnet); err == nil {
			usedNets = append(usedNets, p.Masked())
		}
	}

	var vlan int
	if pin != nil && pin.VLAN != 0 {
		if pin.VLAN < 2 || pin.VLAN > 4009 {
			return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("pinned vlan %d out of range 2-4009", pin.VLAN)
		}
		if usedVLAN[pin.VLAN] {
			return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("pinned vlan %d is already in use", pin.VLAN)
		}
		vlan = pin.VLAN
	} else {
		for v := cfg.VLANStart; v <= cfg.VLANEnd; v++ {
			if !usedVLAN[v] {
				vlan = v
				break
			}
		}
		if vlan == 0 {
			return caasv1alpha1.TenantClusterNetworkSpec{}, ErrVLANExhausted
		}
	}

	var subnet netip.Prefix
	if pin != nil && pin.NodeSubnet != "" {
		p, err := netip.ParsePrefix(pin.NodeSubnet)
		if err != nil || !p.Addr().Is4() {
			return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("pinned nodeSubnet %q is not an IPv4 CIDR", pin.NodeSubnet)
		}
		if p.Masked() != p {
			return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("pinned nodeSubnet %s is not a network address (did you mean %s?)", p, p.Masked())
		}
		if err := cfg.checkOffsets(p.Bits()); err != nil {
			return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("pinned nodeSubnet %s: %w", p, err)
		}
		if o := firstOverlap(p, usedNets); o.IsValid() {
			return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("pinned nodeSubnet %s overlaps %s already in use", p, o)
		}
		subnet = p
	} else {
		var ok bool
		if subnet, ok = cfg.freeSubnet(usedNets); !ok {
			return caasv1alpha1.TenantClusterNetworkSpec{}, ErrSubnetExhausted
		}
	}
	if o := firstOverlap(subnet, cfg.reservedPrefixes()); o.IsValid() {
		return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("nodeSubnet %s overlaps reserved range %s", subnet, o)
	}
	return Build(cfg, ref, vlan, subnet), nil
}

func (c Config) freeSubnet(used []netip.Prefix) (netip.Prefix, bool) {
	base := v4(c.NodeSupernet.Addr())
	step := uint32(1) << (32 - c.SubnetPrefix)
	count := uint32(1) << (c.SubnetPrefix - c.NodeSupernet.Bits())
	for i := uint32(0); i < count; i++ {
		p := netip.PrefixFrom(fromV4(base+i*step), c.SubnetPrefix)
		if !firstOverlap(p, used).IsValid() {
			return p, true
		}
	}
	return netip.Prefix{}, false
}

func Build(cfg Config, ref caasv1alpha1.ClusterReference, vlan int, subnet netip.Prefix) caasv1alpha1.TenantClusterNetworkSpec {
	base := v4(subnet.Masked().Addr())
	spec := caasv1alpha1.TenantClusterNetworkSpec{
		ClusterRef: ref,
		VLAN:       vlan,
		NodeSubnet: subnet.Masked().String(),
		Gateway:    fromV4(base + uint32(cfg.GatewayOffset)).String(),
		HostRange: caasv1alpha1.IPRange{
			Start: fromV4(base + uint32(cfg.HostStart)).String(),
			End:   fromV4(base + uint32(cfg.HostEnd)).String(),
		},
		Pods:      cfg.Pods,
		Services:  cfg.Services,
		DNS:       append([]string(nil), cfg.DNS...),
		Isolation: cfg.isolation(),
	}
	if cfg.lbEnabled() {
		spec.LoadBalancerRange = &caasv1alpha1.IPRange{
			Start: fromV4(base + uint32(cfg.LBStart)).String(),
			End:   fromV4(base + uint32(cfg.LBEnd)).String(),
		}
	}
	return spec
}

func (c Config) isolation() caasv1alpha1.NetworkIsolation {
	iso := caasv1alpha1.NetworkIsolation{AllowInternet: true}
	if c.ControlPlaneVIPPool != "" {
		// 6443: API server. 8132: Konnectivity agents tunnelling out. One target per port, so
		// each becomes its own single-port firewall rule.
		iso.AllowInternal = []caasv1alpha1.NetworkTarget{
			{CIDR: c.ControlPlaneVIPPool, Protocol: "tcp", Ports: []int{6443}},
			{CIDR: c.ControlPlaneVIPPool, Protocol: "tcp", Ports: []int{8132}},
		}
	}
	return iso
}

// FromLegacy keeps the exact addressing of a cluster created before TenantClusterNetwork.
func FromLegacy(cfg Config, ref caasv1alpha1.ClusterReference, a caasv1alpha1.Allocation) (caasv1alpha1.TenantClusterNetworkSpec, error) {
	start, end, ok := strings.Cut(a.HostRange, "-")
	if a.VLAN == 0 || a.NodeSubnet == "" || a.Gateway == "" || !ok {
		return caasv1alpha1.TenantClusterNetworkSpec{}, fmt.Errorf("incomplete legacy allocation %+v", a)
	}
	spec := caasv1alpha1.TenantClusterNetworkSpec{
		ClusterRef: ref,
		VLAN:       a.VLAN,
		NodeSubnet: a.NodeSubnet,
		Gateway:    a.Gateway,
		HostRange:  caasv1alpha1.IPRange{Start: start, End: end},
		Pods:       orDefault(a.PodCIDR, cfg.Pods),
		Services:   orDefault(a.ServiceCIDR, cfg.Services),
		DNS:        append([]string(nil), cfg.DNS...),
		Isolation:  cfg.isolation(),
	}
	return spec, ValidateSpec(spec)
}

func ValidateSpec(s caasv1alpha1.TenantClusterNetworkSpec) error {
	if s.VLAN < 2 || s.VLAN > 4009 {
		return fmt.Errorf("vlan %d out of range 2-4009", s.VLAN)
	}
	subnet, err := netip.ParsePrefix(s.NodeSubnet)
	if err != nil || !subnet.Addr().Is4() {
		return fmt.Errorf("nodeSubnet %q is not an IPv4 CIDR", s.NodeSubnet)
	}
	addr := func(field, v string) (netip.Addr, error) {
		a, err := netip.ParseAddr(v)
		if err != nil || !subnet.Contains(a) {
			return a, fmt.Errorf("%s %q is not an address in %s", field, v, subnet)
		}
		return a, nil
	}
	gw, err := addr("gateway", s.Gateway)
	if err != nil {
		return err
	}
	hs, err := addr("hostRange.start", s.HostRange.Start)
	if err != nil {
		return err
	}
	he, err := addr("hostRange.end", s.HostRange.End)
	if err != nil {
		return err
	}
	if he.Less(hs) {
		return fmt.Errorf("hostRange end %s is before start %s", he, hs)
	}
	if !gw.Less(hs) && !he.Less(gw) {
		return fmt.Errorf("gateway %s lies inside hostRange %s-%s", gw, hs, he)
	}
	if lb := s.LoadBalancerRange; lb != nil {
		ls, err := addr("loadBalancerRange.start", lb.Start)
		if err != nil {
			return err
		}
		le, err := addr("loadBalancerRange.end", lb.End)
		if err != nil {
			return err
		}
		if le.Less(ls) {
			return fmt.Errorf("loadBalancerRange end %s is before start %s", le, ls)
		}
		if !le.Less(hs) && !he.Less(ls) {
			return fmt.Errorf("loadBalancerRange %s-%s overlaps hostRange %s-%s", ls, le, hs, he)
		}
		if !gw.Less(ls) && !le.Less(gw) {
			return fmt.Errorf("gateway %s lies inside loadBalancerRange %s-%s", gw, ls, le)
		}
	}
	for field, c := range map[string]string{"pods": s.Pods, "services": s.Services} {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return fmt.Errorf("%s %q is not a CIDR", field, c)
		}
		if p.Overlaps(subnet) {
			return fmt.Errorf("%s %s overlaps nodeSubnet %s", field, p, subnet)
		}
	}
	return nil
}

func Conflict(s, other caasv1alpha1.TenantClusterNetworkSpec) string {
	if s.VLAN == other.VLAN {
		return fmt.Sprintf("vlan %d", s.VLAN)
	}
	a, errA := netip.ParsePrefix(s.NodeSubnet)
	b, errB := netip.ParsePrefix(other.NodeSubnet)
	if errA == nil && errB == nil && a.Overlaps(b) {
		return fmt.Sprintf("nodeSubnet %s overlaps %s", a, b)
	}
	return ""
}

func HostRangeString(r caasv1alpha1.IPRange) string { return r.Start + "-" + r.End }

// RangeString formats an optional range; nil yields "".
func RangeString(r *caasv1alpha1.IPRange) string {
	if r == nil {
		return ""
	}
	return HostRangeString(*r)
}

func ParseRange(s string) (int, int, error) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok {
		return 0, 0, fmt.Errorf("range %q must be <start>-<end>", s)
	}
	x, err1 := strconv.Atoi(strings.TrimSpace(a))
	y, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("range %q must be <start>-<end> integers", s)
	}
	return x, y, nil
}

func firstOverlap(p netip.Prefix, others []netip.Prefix) netip.Prefix {
	for _, o := range others {
		if p.Overlaps(o) {
			return o
		}
	}
	return netip.Prefix{}
}

func v4(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func fromV4(u uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(u >> 24), byte(u >> 16), byte(u >> 8), byte(u)})
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
