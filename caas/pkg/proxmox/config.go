package proxmox

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type MemMiB int

func (m *MemMiB) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*m = 0
		return nil
	}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			v = k
		} else if k != "current" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid memory %s", b)
		}
		*m = MemMiB(n)
		return nil
	}
	*m = 0
	return nil
}

func (c *QemuConfig) UnmarshalJSON(b []byte) error {
	type plain QemuConfig
	if err := json.Unmarshal(b, (*plain)(c)); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	c.Raw = make(map[string]string, len(raw))
	for k, v := range raw {
		var s string
		if json.Unmarshal(v, &s) == nil {
			c.Raw[k] = s
		} else {
			c.Raw[k] = string(v)
		}
	}
	return nil
}

func (c *QemuConfig) AgentEnabled() bool {
	first, _, _ := strings.Cut(c.Raw["agent"], ",")
	return first == "1" || first == "enabled=1"
}

var nicModels = []string{
	"e1000", "e1000-82540em", "e1000-82544gc", "e1000-82545em", "e1000e", "i82551", "i82557b",
	"i82559er", "ne2k_isa", "ne2k_pci", "pcnet", "rtl8139", "virtio", "vmxnet3",
}

func ParseNetDevice(s string) (NetDevice, error) {
	var n NetDevice
	if s == "" {
		return n, nil
	}
	for _, part := range strings.Split(s, ",") {
		k, v, hasValue := strings.Cut(part, "=")
		var err error
		switch {
		case !hasValue && slices.Contains(nicModels, k):
			n.Model = k
		case k == "model":
			n.Model = v
		case slices.Contains(nicModels, k):
			n.Model, n.MACAddr = k, strings.ToUpper(v)
		case k == "macaddr":
			n.MACAddr = strings.ToUpper(v)
		case k == "bridge":
			n.Bridge = v
		case k == "tag":
			n.Tag, err = strconv.Atoi(v)
		case k == "mtu":
			n.MTU, err = strconv.Atoi(v)
		case k == "firewall":
			n.Firewall = v == "1"
		case hasValue:
			if n.Extra == nil {
				n.Extra = map[string]string{}
			}
			n.Extra[k] = v
		default:
			return NetDevice{}, fmt.Errorf("net device %q: unexpected %q", s, part)
		}
		if err != nil {
			return NetDevice{}, fmt.Errorf("net device %q: %s: %w", s, k, err)
		}
	}
	return n, nil
}

func (n NetDevice) Merge(o NetDevice) NetDevice {
	out := n
	out.Extra = maps.Clone(n.Extra)
	if o.Model != "" {
		out.Model = o.Model
	}
	if o.MACAddr != "" {
		out.MACAddr = strings.ToUpper(o.MACAddr)
	}
	if o.Bridge != "" {
		out.Bridge = o.Bridge
	}
	if o.Tag > 0 {
		out.Tag = o.Tag
	}
	if o.Firewall {
		out.Firewall = true
	}
	if o.MTU > 0 {
		out.MTU = o.MTU
	}
	for k, v := range o.Extra {
		if out.Extra == nil {
			out.Extra = map[string]string{}
		}
		out.Extra[k] = v
	}
	return out
}

func (c *QemuConfig) Diff(o ConfigOptions) ConfigOptions {
	var d ConfigOptions
	if o.Name != "" && o.Name != c.Name {
		d.Name = o.Name
	}
	if o.Description != "" && o.Description != c.Description {
		d.Description = o.Description
	}
	if o.Cores > 0 && o.Cores != c.Cores {
		d.Cores = o.Cores
	}
	if o.Sockets > 0 && o.Sockets != c.Sockets {
		d.Sockets = o.Sockets
	}
	if o.Memory > 0 && o.Memory != int(c.Memory) {
		d.Memory = o.Memory
	}
	if o.Onboot != nil && *o.Onboot != bool(c.Onboot) {
		d.Onboot = o.Onboot
	}
	if o.Agent != nil && *o.Agent != c.AgentEnabled() {
		d.Agent = o.Agent
	}
	if o.Net0 != nil {

		cur, err := ParseNetDevice(c.Net0)
		want := cur.Merge(*o.Net0)
		if err != nil || want.String() != cur.String() {
			d.Net0 = &want
		}
	}
	if o.Tags != nil && !sameSet(o.Tags, c.Tags) {
		d.Tags = o.Tags
	}
	if o.CICustom != "" && o.CICustom != c.Raw["cicustom"] {
		d.CICustom = o.CICustom
	}
	if o.IPConfig0 != "" && o.IPConfig0 != c.Raw["ipconfig0"] {
		d.IPConfig0 = o.IPConfig0
	}
	if o.Nameserver != "" && o.Nameserver != c.Raw["nameserver"] {
		d.Nameserver = o.Nameserver
	}
	if o.SearchDomain != "" && o.SearchDomain != c.Raw["searchdomain"] {
		d.SearchDomain = o.SearchDomain
	}
	for k, v := range o.Extra {
		if c.Raw[k] != v {
			if d.Extra == nil {
				d.Extra = map[string]string{}
			}
			d.Extra[k] = v
		}
	}
	for _, k := range o.Delete {
		if _, ok := c.Raw[k]; ok {
			d.Delete = append(d.Delete, k)
		}
	}
	return d
}

func (o ConfigOptions) Empty() bool {
	return len(o.Keys()) == 0
}

func (o ConfigOptions) Keys() []string {
	v := o.values()
	keys := []string{}
	for k := range v {
		switch k {
		case "digest":
		case "delete":
			for _, d := range strings.Split(v.Get(k), ",") {
				keys = append(keys, "-"+d)
			}
		default:
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}
