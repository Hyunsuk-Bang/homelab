package proxmox

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

type TaskClient struct {
	url  string
	upid UPID
	*ProxmoxClient
}

type UPID string

var upidRe = regexp.MustCompile(`^UPID:([a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?):([0-9A-F]{8}):([0-9A-F]{8,9}):([0-9A-F]{8}):([^:\s]+):([^:\s]*):([^:\s]+):$`)

type TaskInfo struct {
	Node      string
	PID       uint32
	StartTime time.Time
	Type      string
	ID        string
	User      string
}

func (u UPID) Parse() (TaskInfo, error) {
	m := upidRe.FindStringSubmatch(string(u))
	if m == nil {
		return TaskInfo{}, fmt.Errorf("invalid UPID %q", u)
	}
	pid, _ := strconv.ParseUint(m[2], 16, 32)
	start, _ := strconv.ParseInt(m[4], 16, 64)
	return TaskInfo{
		Node:      m[1],
		PID:       uint32(pid),
		StartTime: time.Unix(start, 0),
		Type:      m[5],
		ID:        m[6],
		User:      m[7],
	}, nil
}

type TaskState string

const (
	TaskRunning TaskState = "running"
	TaskStopped TaskState = "stopped"
)

type TaskStatus struct {
	UPID       UPID      `json:"upid"`
	Node       string    `json:"node"`
	Type       string    `json:"type"`
	ID         string    `json:"id"`
	User       string    `json:"user"`
	Status     TaskState `json:"status"`
	ExitStatus string    `json:"exitstatus,omitempty"`
	PID        int64     `json:"pid"`
	PStart     int64     `json:"pstart"`
	StartTime  int64     `json:"starttime"`
}

func (t TaskStatus) Done() bool      { return t.Status == TaskStopped }
func (t TaskStatus) Succeeded() bool { return t.Done() && t.ExitStatus == "OK" }
func (t TaskStatus) Err() error {
	if !t.Done() || t.ExitStatus == "OK" {
		return nil
	}
	return fmt.Errorf("task %s (%s %s) failed: %s", t.UPID, t.Type, t.ID, t.ExitStatus)
}
func (t TaskStatus) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("type", t.Type),
		slog.String("id", t.ID),
		slog.String("node", t.Node),
		slog.String("status", string(t.Status)),
		slog.String("upid", string(t.UPID)),
	}
	if t.ExitStatus != "" {
		attrs = append(attrs, slog.String("exitstatus", t.ExitStatus))
	}
	return slog.GroupValue(attrs...)
}

type TaskEntry struct {
	UPID      UPID   `json:"upid"`
	Node      string `json:"node"`
	Type      string `json:"type"`
	ID        string `json:"id"`
	User      string `json:"user"`
	Status    string `json:"status,omitempty"`
	StartTime int64  `json:"starttime"`
	EndTime   int64  `json:"endtime,omitempty"`
}

func (t TaskEntry) Running() bool { return t.EndTime == 0 }

type TaskFilter struct {
	VMID   int
	Active bool
	Limit  int
}

func (nc *NodeClient) Tasks(ctx context.Context, f TaskFilter) ([]TaskEntry, error) {
	v := url.Values{}
	if f.VMID != 0 {
		v.Set("vmid", strconv.Itoa(f.VMID))
	}
	if f.Active {
		v.Set("source", "active")
	}
	if f.Limit > 0 {
		v.Set("limit", strconv.Itoa(f.Limit))
	}
	u := nc.url + "/tasks"
	if len(v) > 0 {
		u += "?" + v.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	var tasks []TaskEntry
	if err := nc.Do(ctx, req, &tasks); err != nil {
		return nil, err
	}
	keep := tasks[:0]
	for _, t := range tasks {
		if (f.Active && !t.Running()) || (f.VMID != 0 && t.ID != strconv.Itoa(f.VMID)) {
			continue
		}
		keep = append(keep, t)
	}
	return keep, nil
}

func (nc *NodeClient) Task(upid UPID) *TaskClient {
	return &TaskClient{
		nc.url + "/tasks/" + string(upid),
		upid,
		nc.ProxmoxClient,
	}
}

func (tc *TaskClient) Status(ctx context.Context) (*TaskStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tc.url+"/status", nil)
	if err != nil {
		return nil, err
	}
	var ts TaskStatus
	if err := tc.Do(ctx, req, &ts); err != nil {
		return nil, err
	}
	return &ts, nil
}

type PollOption struct {
	Interval time.Duration
}

func (tc *TaskClient) Poll(ctx context.Context, opts PollOption) (*TaskStatus, error) {
	sts, err := tc.Status(ctx)
	if err != nil {
		return nil, err
	}
	for !sts.Done() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(opts.Interval):
		}
		sts, err = tc.Status(ctx)
		if err != nil {
			return nil, err
		}
	}
	return sts, nil
}
