package proxmox

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"k8s.io/utils/ptr"
)

const template117 = `{"onboot":0,"tags":"caas-k8s-v1.37.2","cpu":"kvm64","net0":"e1000=BC:24:11:E8:32:B2,bridge=vmbr0",
	"cores":2,"digest":"8890a592","smbios1":"uuid=4a31eb16-2837-4be6-a33c-2ebe39657eab","memory":"2048","sockets":2,
	"agent":"1","boot":"order=scsi0;net0"}`

func mustConfig(t *testing.T, js string) *QemuConfig {
	t.Helper()
	var c QemuConfig
	if err := json.Unmarshal([]byte(js), &c); err != nil {
		t.Fatal(err)
	}
	return &c
}

func TestQemuConfigUnmarshal(t *testing.T) {
	c := mustConfig(t, template117)
	if c.Cores != 2 || c.Sockets != 2 || c.Memory != 2048 || bool(c.Onboot) || !c.AgentEnabled() ||
		c.Net0 != "e1000=BC:24:11:E8:32:B2,bridge=vmbr0" || !slices.Equal(c.Tags, []string{"caas-k8s-v1.37.2"}) {
		t.Errorf("typed fields = %+v", c)
	}
	if c.Raw["smbios1"] != "uuid=4a31eb16-2837-4be6-a33c-2ebe39657eab" || c.Raw["cores"] != "2" || c.Raw["onboot"] != "0" {
		t.Errorf("Raw = %v", c.Raw)
	}

	for js, want := range map[string]MemMiB{
		`{"memory":2048}`:                   2048,
		`{"memory":"4096"}`:                 4096,
		`{"memory":"current=8192"}`:         8192,
		`{"memory":"current=1024,other=x"}`: 1024,
		`{}`:                                0,
	} {
		if got := mustConfig(t, js).Memory; got != want {
			t.Errorf("%s: Memory = %d, want %d", js, got, want)
		}
	}
	for js, want := range map[string]bool{
		`{"agent":"1"}`: true, `{"agent":1}`: true, `{"agent":"enabled=1,fstrim_cloned_disks=1"}`: true,
		`{"agent":"0"}`: false, `{"agent":"enabled=0"}`: false, `{}`: false,
	} {
		if got := mustConfig(t, js).AgentEnabled(); got != want {
			t.Errorf("%s: AgentEnabled = %v, want %v", js, got, want)
		}
	}
	if err := json.Unmarshal([]byte(`{"memory":"lots"}`), &QemuConfig{}); err == nil {
		t.Error("want an error for a non-numeric memory")
	}
}

func TestParseNetDevice(t *testing.T) {
	for in, want := range map[string]NetDevice{
		"":                                     {},
		"e1000=BC:24:11:E8:32:B2,bridge=vmbr0": {Model: "e1000", MACAddr: "BC:24:11:E8:32:B2", Bridge: "vmbr0"},
		"virtio=bc:24:11:aa:bb:cc,bridge=vmbr1,firewall=1,tag=31,mtu=1450": {Model: "virtio", MACAddr: "BC:24:11:AA:BB:CC", Bridge: "vmbr1", Firewall: true, Tag: 31, MTU: 1450},
		"model=virtio,macaddr=BC:24:11:AA:BB:CC,bridge=vmbr0":              {Model: "virtio", MACAddr: "BC:24:11:AA:BB:CC", Bridge: "vmbr0"},
		"virtio,bridge=vmbr0": {Model: "virtio", Bridge: "vmbr0"},
		"virtio=BC:24:11:AA:BB:CC,bridge=vmbr0,queues=4,firewall=0": {Model: "virtio", MACAddr: "BC:24:11:AA:BB:CC", Bridge: "vmbr0", Extra: map[string]string{"queues": "4"}},
	} {
		got, err := ParseNetDevice(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got.String() != want.String() {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"virtio,tag=x", "virtio,bogus"} {
		if _, err := ParseNetDevice(bad); err == nil {
			t.Errorf("ParseNetDevice(%q) = nil error", bad)
		}
	}
}

func TestNetDeviceMerge(t *testing.T) {
	cur := NetDevice{Model: "e1000", MACAddr: "BC:24:11:E8:32:B2", Bridge: "vmbr0", Firewall: true, Tag: 10, Extra: map[string]string{"queues": "4"}}
	for _, c := range []struct {
		name string
		o    NetDevice
		want string
	}{
		{"nothing set keeps everything", NetDevice{}, cur.String()},
		{"bridge only: MAC, VLAN, firewall, extras survive", NetDevice{Bridge: "vmbr1"},
			"model=e1000,macaddr=BC:24:11:E8:32:B2,bridge=vmbr1,tag=10,firewall=1,queues=4"},
		{"pinned MAC, any case", NetDevice{MACAddr: "bc:24:11:00:00:09"},
			"model=e1000,macaddr=BC:24:11:00:00:09,bridge=vmbr0,tag=10,firewall=1,queues=4"},
		{"model and VLAN", NetDevice{Model: "virtio", Tag: 31},
			"model=virtio,macaddr=BC:24:11:E8:32:B2,bridge=vmbr0,tag=31,firewall=1,queues=4"},
	} {
		if got := cur.Merge(c.o).String(); got != c.want {
			t.Errorf("%s:\n  got  %s\n  want %s", c.name, got, c.want)
		}
	}
	cur.Merge(NetDevice{Extra: map[string]string{"rate": "10"}})
	if _, ok := cur.Extra["rate"]; ok {
		t.Error("Merge modified its receiver's Extra")
	}
}

func TestDiff(t *testing.T) {
	c := mustConfig(t, template117)
	for _, c2 := range []struct {
		name string
		o    ConfigOptions
		want []string
	}{
		{"nothing asked", ConfigOptions{}, []string{}},
		{"same values", ConfigOptions{Cores: 2, Sockets: 2, Memory: 2048, Onboot: ptr.To(false), Agent: ptr.To(true),
			Tags: []string{"caas-k8s-v1.37.2"}, Net0: &NetDevice{Bridge: "vmbr0"}}, []string{}},
		{"net0 same, written the other way", ConfigOptions{Net0: &NetDevice{Model: "e1000", MACAddr: "bc:24:11:e8:32:b2", Bridge: "vmbr0"}}, []string{}},
		{"cores and memory", ConfigOptions{Cores: 4, Sockets: 2, Memory: 4096}, []string{"cores", "memory"}},
		{"net0 bridge", ConfigOptions{Net0: &NetDevice{Bridge: "vmbr1"}}, []string{"net0"}},
		{"onboot, agent", ConfigOptions{Onboot: ptr.To(true), Agent: ptr.To(false)}, []string{"agent", "onboot"}},
		{"tags, other order", ConfigOptions{Tags: []string{"b", "caas-k8s-v1.37.2"}}, []string{"tags"}},
		{"tags removed", ConfigOptions{Tags: []string{}}, []string{"-tags"}},
		{"extra and cloud-init", ConfigOptions{Extra: map[string]string{"cpu": "host", "boot": "order=scsi0;net0"}, IPConfig0: "ip=dhcp"},
			[]string{"cpu", "ipconfig0"}},
		{"delete only what's there", ConfigOptions{Delete: []string{"smbios1", "ide2"}}, []string{"-smbios1"}},
	} {
		got := c.Diff(c2.o)
		if !slices.Equal(got.Keys(), c2.want) {
			t.Errorf("%s: diff keys %v, want %v", c2.name, got.Keys(), c2.want)
		}
		if got.Empty() != (len(c2.want) == 0) {
			t.Errorf("%s: Empty() = %v", c2.name, got.Empty())
		}
	}
	d := c.Diff(ConfigOptions{Net0: &NetDevice{Bridge: "vmbr1", Tag: 31}})
	if d.Net0 == nil || d.Net0.MACAddr != "BC:24:11:E8:32:B2" || d.Net0.Model != "e1000" {
		t.Errorf("net0 diff must keep the current MAC and model, got %+v", d.Net0)
	}
	if d := c.Diff(ConfigOptions{Cores: 4, Digest: "x"}); d.Digest != "" {
		t.Error("Diff must not copy Digest")
	}
}

func TestDiffSettles(t *testing.T) {
	want := ConfigOptions{
		Cores: 4, Sockets: 1, Memory: 8192, Onboot: ptr.To(true), Agent: ptr.To(true),
		Net0: &NetDevice{Model: "virtio", Bridge: "vmbr1", Tag: 31, Firewall: true},
		Tags: []string{"worker", "caas"}, IPConfig0: "ip=dhcp", Extra: map[string]string{"cpu": "host"},
		Delete: []string{"smbios1"},
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(template117), &raw); err != nil {
		t.Fatal(err)
	}
	for round := range 3 {
		var c QemuConfig
		b, _ := json.Marshal(raw)
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		d := c.Diff(want)
		if d.Empty() {
			if round != 1 {
				t.Fatalf("settled after %d rounds, want exactly 1", round)
			}
			return
		}
		for k, vs := range d.values() {
			v := vs[0]
			switch k {
			case "delete":
				for _, key := range strings.Split(v, ",") {
					delete(raw, key)
				}
			case "net0":
				n, _ := ParseNetDevice(v)
				raw[k] = fmt.Sprintf("%s=%s,bridge=%s,firewall=1,tag=%d", n.Model, n.MACAddr, n.Bridge, n.Tag)
			case "cores", "sockets", "onboot":
				raw[k] = json.Number(v)
			default:
				raw[k] = v
			}
		}
	}
	t.Fatalf("diff never settled; config now %v", slices.Sorted(maps.Keys(raw)))
}

func TestConfigOptionsKeys(t *testing.T) {
	o := ConfigOptions{Cores: 2, Digest: "d", Tags: []string{}, Delete: []string{"ide2"}, Net0: &NetDevice{}}
	if got := o.Keys(); !slices.Equal(got, []string{"-ide2", "-tags", "cores", "net0"}) {
		t.Errorf("Keys = %v", got)
	}
	if !(ConfigOptions{Digest: "only"}).Empty() {
		t.Error("a digest alone changes nothing")
	}
}
