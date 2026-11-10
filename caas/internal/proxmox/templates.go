/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

// Package proxmox discovers worker image templates on the Proxmox cluster by tag.
package proxmox

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/version"
)

// TagPrefix marks a host-local worker template; the rest of the tag is the Kubernetes
// version (caas-k8s-v1.34.3). Golden images on shared storage use a different tag.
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
	// CacheTTL bounds how stale discovery may be; 0 means 30s.
	CacheTTL time.Duration
}

type Client struct {
	base, auth string
	ttl        time.Duration
	http       *http.Client

	mu     sync.Mutex
	cached []Template
	at     time.Time
}

func New(cfg Config) *Client {
	ttl := cfg.CacheTTL
	if ttl == 0 {
		ttl = 30 * time.Second
	}
	return &Client{
		base: strings.TrimSuffix(strings.TrimSuffix(cfg.URL, "/"), "/api2/json"),
		auth: fmt.Sprintf("PVEAPIToken=%s=%s", cfg.TokenID, cfg.Secret),
		ttl:  ttl,
		http: &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify}, //nolint:gosec // self-signed PVE certs
		}},
	}
}

// Templates returns the tagged templates on online nodes, cached for the TTL.
func (c *Client) Templates(ctx context.Context) ([]Template, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached != nil && time.Since(c.at) < c.ttl {
		return c.cached, nil
	}
	res, err := c.resources(ctx)
	if err != nil {
		return nil, err
	}
	c.cached, c.at = parse(res), time.Now()
	return c.cached, nil
}

type resource struct {
	Type     string `json:"type"`
	Node     string `json:"node"`
	Status   string `json:"status"`
	VMID     int    `json:"vmid"`
	Template int    `json:"template"`
	Tags     string `json:"tags"`
}

func (c *Client) resources(ctx context.Context) ([]resource, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api2/json/cluster/resources", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.auth)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("proxmox: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("proxmox: GET /cluster/resources: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Data []resource `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("proxmox: decode resources: %w", err)
	}
	return body.Data, nil
}

// parse keeps one template per (node, version), the highest VMID, skipping offline nodes.
func parse(res []resource) []Template {
	online := map[string]bool{}
	for _, r := range res {
		if r.Type == "node" && r.Status == "online" {
			online[r.Node] = true
		}
	}
	type key struct{ node, ver string }
	best := map[key]Template{}
	for _, r := range res {
		if r.Type != "qemu" || r.Template != 1 || !online[r.Node] {
			continue
		}
		for _, tag := range strings.FieldsFunc(r.Tags, func(c rune) bool { return c == ';' || c == ',' || c == ' ' }) {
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

// Versions lists the distinct versions, newest first.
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

// ForVersion returns the templates for one version, ordered by node.
func ForVersion(ts []Template, v string) []Template {
	var out []Template
	for _, t := range ts {
		if t.Version == v {
			out = append(out, t)
		}
	}
	return out
}
