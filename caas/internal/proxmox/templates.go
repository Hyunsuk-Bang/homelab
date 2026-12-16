/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package proxmox

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/version"

	pve "github.com/hbang/caas/pkg/proxmox"
)

const TagPrefix = "caas-k8s-"

type Template struct {
	Node    string
	VMID    int
	Version string
}

type Config struct {
	URL                string
	TokenID            string
	Secret             string
	InsecureSkipVerify bool

	CacheTTL time.Duration
}

type Client struct {
	api *pve.ProxmoxClient
	ttl time.Duration

	mu     sync.Mutex
	cached []Template
	at     time.Time
}

func New(cfg Config) *Client {
	ttl := cfg.CacheTTL
	if ttl == 0 {
		ttl = 30 * time.Second
	}
	base := strings.TrimSuffix(strings.TrimSuffix(cfg.URL, "/"), "/api2/json")
	hc := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify}, //nolint:gosec // self-signed PVE certs
	}}
	return &Client{
		api: pve.New(base+"/api2/json", cfg.TokenID, cfg.Secret, pve.WithHTTPClient(hc)),
		ttl: ttl,
	}
}

func (c *Client) Templates(ctx context.Context) ([]Template, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached != nil && time.Since(c.at) < c.ttl {
		return c.cached, nil
	}
	res, err := c.api.Cluster().Resources(ctx)
	if err != nil {
		return nil, fmt.Errorf("proxmox: %w", err)
	}
	c.cached, c.at = parse(*res), time.Now()
	return c.cached, nil
}

func parse(res pve.ClusterResources) []Template {
	online := map[string]bool{}
	for _, r := range res {
		if r.Type == "node" && r.Status == "online" {
			online[r.Node] = true
		}
	}
	type key struct{ node, ver string }
	best := map[key]Template{}
	for _, r := range res {
		if r.Type != "qemu" || !bool(r.Template) || !online[r.Node] {
			continue
		}
		for _, tag := range r.Tags {
			v, ok := strings.CutPrefix(tag, TagPrefix)
			if !ok {
				continue
			}
			if _, err := version.ParseGeneric(v); err != nil {
				continue
			}
			if !strings.HasPrefix(v, "v") {
				v = "v" + v
			}
			k := key{r.Node, v}
			if cur, ok := best[k]; !ok || r.VMID > cur.VMID {
				best[k] = Template{Node: r.Node, VMID: r.VMID, Version: v}
			}
		}
	}
	out := make([]Template, 0, len(best))
	for _, t := range best {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Version != out[j].Version {
			return out[i].Version < out[j].Version
		}
		return out[i].Node < out[j].Node
	})
	return out
}

func Versions(ts []Template) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range ts {
		if !seen[t.Version] {
			seen[t.Version] = true
			out = append(out, t.Version)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, errA := version.ParseGeneric(out[i])
		b, errB := version.ParseGeneric(out[j])
		if errA != nil || errB != nil {
			return out[i] > out[j]
		}
		return b.LessThan(a)
	})
	return out
}

func ForVersion(ts []Template, v string) []Template {
	var out []Template
	for _, t := range ts {
		if t.Version == v {
			out = append(out, t)
		}
	}
	return out
}
