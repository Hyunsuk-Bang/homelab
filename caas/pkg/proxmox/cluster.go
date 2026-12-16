package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type ClusterClient struct {
	url string
	*ProxmoxClient
}

func (pc *ProxmoxClient) Cluster() *ClusterClient {
	return &ClusterClient{
		pc.url + "/cluster",
		pc,
	}
}

type ClusterResource struct {
	ID   string `json:"id"`
	Type string `json:"type"`

	VMID     int     `json:"vmid,omitempty"`
	Name     string  `json:"name,omitempty"`
	Node     string  `json:"node,omitempty"`
	Status   string  `json:"status,omitempty"`
	Template PVEBool `json:"template,omitempty"`
	Tags     Tags    `json:"tags,omitempty"`
	Lock     string  `json:"lock,omitempty"`
	Pool     string  `json:"pool,omitempty"`
	HAState  string  `json:"hastate,omitempty"`

	CPU       float64 `json:"cpu,omitempty"`
	MaxCPU    float64 `json:"maxcpu,omitempty"`
	Mem       int64   `json:"mem,omitempty"`
	MaxMem    int64   `json:"maxmem,omitempty"`
	MemHost   int64   `json:"memhost,omitempty"`
	Disk      int64   `json:"disk,omitempty"`
	MaxDisk   int64   `json:"maxdisk,omitempty"`
	DiskRead  int64   `json:"diskread,omitempty"`
	DiskWrite int64   `json:"diskwrite,omitempty"`
	NetIn     int64   `json:"netin,omitempty"`
	NetOut    int64   `json:"netout,omitempty"`
	Uptime    int64   `json:"uptime,omitempty"`

	CgroupMode int    `json:"cgroup-mode,omitempty"`
	HostArch   string `json:"host-arch,omitempty"`
	Level      string `json:"level,omitempty"`

	Storage    string  `json:"storage,omitempty"`
	Content    string  `json:"content,omitempty"`
	Shared     PVEBool `json:"shared,omitempty"`
	PluginType string  `json:"plugintype,omitempty"`

	SDN         string `json:"sdn,omitempty"`
	ZoneType    string `json:"zone-type,omitempty"`
	Network     string `json:"network,omitempty"`
	NetworkType string `json:"network-type,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
}
type ClusterResources []ClusterResource

type Tags []string

func (t *Tags) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}

	*t = strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || r == ' ' })
	return nil
}

func (crs ClusterResources) VMIDs() []int {
	ids := make([]int, 0, len(crs))
	for _, cr := range crs {
		ids = append(ids, cr.VMID)
	}
	return ids
}

func (r ClusterResource) HasTag(tag string) bool {
	return slices.Contains(r.Tags, tag)
}

func (cc *ClusterClient) Resources(ctx context.Context) (*ClusterResources, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cc.url+"/resources", nil)
	if err != nil {
		return nil, err
	}
	var cr ClusterResources
	if err := cc.Do(ctx, req, &cr); err != nil {
		return nil, err
	}
	return &cr, nil
}

type VmID int

func (cc *ClusterClient) NextID(ctx context.Context) (*VmID, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cc.url+"/nextid", nil)
	if err != nil {
		return nil, err
	}
	var viStr string
	if err := cc.Do(ctx, req, &viStr); err != nil {
		return nil, err
	}

	var vi VmID
	if i, err := strconv.Atoi(viStr); err != nil {
		return nil, err
	} else {
		vi = VmID(i)
	}
	return &vi, nil
}

func (v *VmID) Int() int {
	return int(*v)
}

func (v *VmID) String() string {
	return fmt.Sprintf("%d", v.Int())
}
