package proxmox

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type QemuClient struct {
	nodeID string
	url    string
	*NodeClient
}

func (nc *NodeClient) Qemu(id string) *QemuClient {
	return &QemuClient{
		id,
		nc.url + "/qemu/" + id,
		nc,
	}
}

func (qc *QemuClient) Clone(ctx context.Context, opts CloneOptions) (*UPID, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qc.url+"/clone", strings.NewReader(opts.values().Encode()))
	if err != nil {
		return nil, err
	}
	var upid UPID
	if err := qc.Do(ctx, req, &upid); err != nil {
		return nil, err
	}
	return &upid, nil
}

type QemuConfig struct {
	Name        string  `json:"name,omitempty"`
	Description string  `json:"description,omitempty"`
	Digest      string  `json:"digest,omitempty"`
	Lock        string  `json:"lock,omitempty"`
	Tags        Tags    `json:"tags,omitempty"`
	Template    PVEBool `json:"template,omitempty"`
	Cores       int     `json:"cores,omitempty"`
	Sockets     int     `json:"sockets,omitempty"`
	Memory      MemMiB  `json:"memory,omitempty"`
	Onboot      PVEBool `json:"onboot,omitempty"`
	Net0        string  `json:"net0,omitempty"`

	Raw map[string]string `json:"-"`
}

func (qc *QemuClient) GetConfig(ctx context.Context) (*QemuConfig, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qc.url+"/config", nil)
	if err != nil {
		return nil, err
	}
	var c QemuConfig
	if err := qc.Do(ctx, req, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func (qc *QemuClient) UpdateConfig(ctx context.Context, o ConfigOptions) error {
	v := o.values()
	if len(v) == 0 {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, qc.url+"/config", strings.NewReader(v.Encode()))
	if err != nil {
		return err
	}
	return qc.Do(ctx, req, nil)
}

func (qc *QemuClient) Resize() {

}

type QemuState string

const (
	QemuRunning QemuState = "running"
	QemuStopped QemuState = "stopped"
)

type QemuStatus struct {
	VMID      int       `json:"vmid"`
	Name      string    `json:"name,omitempty"`
	Status    QemuState `json:"status"`
	QMPStatus string    `json:"qmpstatus,omitempty"`
	Lock      string    `json:"lock,omitempty"`
	Tags      string    `json:"tags,omitempty"`
	Template  PVEBool   `json:"template,omitempty"`

	Uptime int64 `json:"uptime"`
	PID    int64 `json:"pid,omitempty"`

	CPU     float64 `json:"cpu"`
	CPUs    float64 `json:"cpus"`
	Mem     int64   `json:"mem"`
	MaxMem  int64   `json:"maxmem"`
	MemHost int64   `json:"memhost,omitempty"`
	FreeMem int64   `json:"freemem,omitempty"`
	Balloon int64   `json:"balloon,omitempty"`

	MaxDisk   int64 `json:"maxdisk"`
	DiskRead  int64 `json:"diskread"`
	DiskWrite int64 `json:"diskwrite"`
	NetIn     int64 `json:"netin"`
	NetOut    int64 `json:"netout"`

	Agent  PVEBool `json:"agent,omitempty"`
	Serial PVEBool `json:"serial,omitempty"`
	Spice  PVEBool `json:"spice,omitempty"`

	RunningMachine string `json:"running-machine,omitempty"`
	RunningQEMU    string `json:"running-qemu,omitempty"`

	HA struct {
		Managed PVEBool `json:"managed"`
		State   string  `json:"state,omitempty"`
	} `json:"ha"`

	PressureCPUSome    float64 `json:"pressurecpusome,omitempty"`
	PressureCPUFull    float64 `json:"pressurecpufull,omitempty"`
	PressureIOSome     float64 `json:"pressureiosome,omitempty"`
	PressureIOFull     float64 `json:"pressureiofull,omitempty"`
	PressureMemorySome float64 `json:"pressurememorysome,omitempty"`
	PressureMemoryFull float64 `json:"pressurememoryfull,omitempty"`
}

func (qc *QemuClient) Status(ctx context.Context) (*QemuStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qc.url+"/status/current", nil)
	if err != nil {
		return nil, err
	}
	var qs QemuStatus
	if err := qc.Do(ctx, req, &qs); err != nil {
		return nil, err
	}
	return &qs, err
}

func (qc *QemuClient) power(ctx context.Context, action string, v url.Values) (*UPID, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qc.url+"/status/"+action, strings.NewReader(v.Encode()))
	if err != nil {
		return nil, err
	}
	var upid UPID
	err = qc.Do(ctx, req, &upid)
	return &upid, err
}
func (qc *QemuClient) Start(ctx context.Context, o StartOptions) (*UPID, error) {
	return qc.power(ctx, "start", o.values())
}
func (qc *QemuClient) Stop(ctx context.Context, o StopOptions) (*UPID, error) {
	return qc.power(ctx, "stop", o.values())
}
func (qc *QemuClient) Shutdown(ctx context.Context, o ShutdownOptions) (*UPID, error) {
	return qc.power(ctx, "shutdown", o.values())
}
func (qc *QemuClient) Suspend(ctx context.Context, o SuspendOptions) (*UPID, error) {
	return qc.power(ctx, "suspend", o.values())
}
func (qc *QemuClient) Reboot(ctx context.Context, o RebootOptions) (*UPID, error) {
	return qc.power(ctx, "reboot", o.values())
}
func (qc *QemuClient) Reset(ctx context.Context) (*UPID, error) {
	return qc.power(ctx, "reset", nil)
}
func (qc *QemuClient) Resume(ctx context.Context) (*UPID, error) {
	return qc.power(ctx, "resume", nil)
}

func (qc *QemuClient) Delete(ctx context.Context) (*UPID, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, qc.url, nil)
	if err != nil {
		return nil, err
	}
	var upid UPID
	err = qc.Do(ctx, req, &upid)
	return &upid, err

}

type StartOptions struct {
	Timeout  time.Duration
	Machine  string
	ForceCPU string
}

type StopOptions struct {
	Timeout          time.Duration
	KeepActive       bool
	OverruleShutdown bool
}

type ShutdownOptions struct {
	Timeout    time.Duration
	ForceStop  bool
	KeepActive bool
}

type SuspendOptions struct {
	ToDisk       bool
	StateStorage string
}

type RebootOptions struct {
	Timeout time.Duration
}

type DiskFormat string

const (
	DiskFormatRaw   DiskFormat = "raw"
	DiskFormatQcow2 DiskFormat = "qcow2"
	DiskFormatVMDK  DiskFormat = "vmdk"
)

type CloneOptions struct {
	NewID int

	Name        string
	Description string
	Pool        string
	SnapName    string
	Full        bool
	Storage     string
	Format      DiskFormat
	Target      string
	BWLimit     *int
}

type ConfigOptions struct {
	Name        string
	Description string
	Cores       int
	Sockets     int
	Memory      int
	Onboot      *bool
	Agent       *bool

	// Net0 replaces the whole net0 line. Set MACAddr to keep the current MAC: without it,
	// Proxmox generates a new one.
	Net0 *NetDevice

	Tags []string

	CICustom     string
	IPConfig0    string
	Nameserver   string
	SearchDomain string

	Delete []string

	Digest string

	Extra map[string]string
}

type NetDevice struct {
	Model    string
	MACAddr  string
	Bridge   string
	Tag      int
	Firewall bool
	MTU      int

	Extra map[string]string
}

func (n NetDevice) String() string {
	model := n.Model
	if model == "" {
		model = "virtio"
	}
	parts := []string{"model=" + model}
	if n.MACAddr != "" {
		parts = append(parts, "macaddr="+n.MACAddr)
	}
	if n.Bridge != "" {
		parts = append(parts, "bridge="+n.Bridge)
	}
	if n.Tag > 0 {
		parts = append(parts, "tag="+strconv.Itoa(n.Tag))
	}
	if n.Firewall {
		parts = append(parts, "firewall=1")
	}
	if n.MTU > 0 {
		parts = append(parts, "mtu="+strconv.Itoa(n.MTU))
	}
	for _, k := range slices.Sorted(maps.Keys(n.Extra)) {
		parts = append(parts, k+"="+n.Extra[k])
	}
	return strings.Join(parts, ",")
}

func (o ConfigOptions) values() url.Values {
	v := url.Values{}
	setIf(v, "name", o.Name)
	setIf(v, "description", o.Description)
	setInt(v, "cores", o.Cores)
	setInt(v, "sockets", o.Sockets)
	setInt(v, "memory", o.Memory)
	setBoolPtr(v, "onboot", o.Onboot)
	setBoolPtr(v, "agent", o.Agent)
	if o.Net0 != nil {
		v.Set("net0", o.Net0.String())
	}
	setIf(v, "cicustom", o.CICustom)
	setIf(v, "ipconfig0", o.IPConfig0)
	setIf(v, "nameserver", o.Nameserver)
	setIf(v, "searchdomain", o.SearchDomain)
	setIf(v, "digest", o.Digest)
	for k, val := range o.Extra {
		v.Set(k, val)
	}

	del := append([]string(nil), o.Delete...)
	if o.Tags != nil {
		if len(o.Tags) == 0 {
			del = append(del, "tags")
		} else {
			v.Set("tags", strings.Join(o.Tags, ";"))
		}
	}
	if len(del) > 0 {
		v.Set("delete", strings.Join(del, ","))
	}
	return v
}

func setInt(v url.Values, key string, i int) {
	if i > 0 {
		v.Set(key, strconv.Itoa(i))
	}
}

func setBoolPtr(v url.Values, key string, b *bool) {
	if b == nil {
		return
	}
	if *b {
		v.Set(key, "1")
	} else {
		v.Set(key, "0")
	}
}

func (o CloneOptions) values() url.Values {
	v := url.Values{}
	v.Set("newid", strconv.Itoa(o.NewID))
	setIf(v, "name", o.Name)
	setIf(v, "description", o.Description)
	setIf(v, "pool", o.Pool)
	setIf(v, "snapname", o.SnapName)
	setIf(v, "storage", o.Storage)
	setIf(v, "format", string(o.Format))
	setIf(v, "target", o.Target)
	if o.Full {
		v.Set("full", "1")
	}
	if o.BWLimit != nil {
		v.Set("bwlimit", strconv.Itoa(*o.BWLimit))
	}
	return v
}

func setIf(v url.Values, key, val string) {
	if val != "" {
		v.Set(key, val)
	}
}

func (o StartOptions) values() url.Values {
	v := url.Values{}
	setSeconds(v, "timeout", o.Timeout)
	setIf(v, "machine", o.Machine)
	setIf(v, "force-cpu", o.ForceCPU)
	return v
}

func (o StopOptions) values() url.Values {
	v := url.Values{}
	setSeconds(v, "timeout", o.Timeout)
	setBool(v, "keepActive", o.KeepActive)
	setBool(v, "overrule-shutdown", o.OverruleShutdown)
	return v
}

func (o ShutdownOptions) values() url.Values {
	v := url.Values{}
	setSeconds(v, "timeout", o.Timeout)
	setBool(v, "forceStop", o.ForceStop)
	setBool(v, "keepActive", o.KeepActive)
	return v
}

func (o SuspendOptions) values() url.Values {
	v := url.Values{}
	setBool(v, "todisk", o.ToDisk)
	setIf(v, "statestorage", o.StateStorage)
	return v
}

func (o RebootOptions) values() url.Values {
	v := url.Values{}
	setSeconds(v, "timeout", o.Timeout)
	return v
}

func setBool(v url.Values, key string, b bool) {
	if b {
		v.Set(key, "1")
	}
}

func setSeconds(v url.Values, key string, d time.Duration) {
	if d > 0 {
		v.Set(key, strconv.Itoa(int(d.Seconds())))
	}
}
