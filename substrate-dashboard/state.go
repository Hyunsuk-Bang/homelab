package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

var (
	workerPoolsGVR    = schema.GroupVersionResource{Group: "ate.dev", Version: "v1", Resource: "workerpools"}
	sandboxConfigsGVR = schema.GroupVersionResource{Group: "ate.dev", Version: "v1", Resource: "sandboxconfigs"}
)

// Snapshot is everything the page shows, gathered in one pass. Control-plane resources (they live
// in Substrate's Postgres, not etcd) are protojson, so field names and enums match ateapi.proto;
// note that protojson writes int64 fields as strings.
type Snapshot struct {
	GeneratedAt    time.Time         `json:"generatedAt"`
	Cluster        string            `json:"cluster"`
	Principal      string            `json:"principal"`
	Links          map[string]string `json:"links"`
	Errors         map[string]string `json:"errors"`
	Atespaces      []json.RawMessage `json:"atespaces"`
	Actors         []json.RawMessage `json:"actors"`
	Workers        []json.RawMessage `json:"workers"`
	Templates      []json.RawMessage `json:"templates"`
	Tags           []json.RawMessage `json:"tags"`
	WorkerPools    []map[string]any  `json:"workerPools"`
	SandboxConfigs []map[string]any  `json:"sandboxConfigs"`
	Nodes          []NodeInfo        `json:"nodes"`
	Pods           []PodInfo         `json:"pods"`
}

type NodeInfo struct {
	Name           string `json:"name"`
	Ready          bool   `json:"ready"`
	InternalIP     string `json:"internalIP"`
	KubeletVersion string `json:"kubeletVersion"`
}

type PodInfo struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	App       string    `json:"app"`
	Phase     string    `json:"phase"`
	Ready     int       `json:"ready"`
	Total     int       `json:"total"`
	Restarts  int32     `json:"restarts"`
	Node      string    `json:"node"`
	Created   time.Time `json:"created"`
}

type collector struct {
	api       apiReader
	cs        kubernetes.Interface
	dyn       dynamic.Interface
	cluster   string
	principal string
	links     map[string]string
	podNS     []string
}

func (c *collector) collect(ctx context.Context) *Snapshot {
	s := &Snapshot{
		GeneratedAt: time.Now().UTC(),
		Cluster:     c.cluster,
		Principal:   c.principal,
		Links:       c.links,
		Errors:      map[string]string{},
	}
	var mu sync.Mutex
	fail := func(section string, err error) {
		mu.Lock()
		defer mu.Unlock()
		s.Errors[section] = err.Error()
	}

	var wg sync.WaitGroup
	run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }

	run(func() {
		atespaces, err := listAll(ctx, func(tok string) ([]*ateapi.Atespace, string, error) {
			r, err := c.api.ListAtespaces(ctx, &ateapi.ListAtespacesRequest{Options: page(tok)})
			return r.GetAtespaces(), r.GetNextPageToken(), err
		})
		if err != nil {
			fail("atespaces", err)
			return
		}
		s.Atespaces = toJSON(atespaces)
		// Templates and tags are listed one atespace at a time.
		var templates []*ateapi.ActorTemplate
		var tags []*ateapi.Tag
		for _, a := range atespaces {
			name := a.GetMetadata().GetName()
			t, err := listAll(ctx, func(tok string) ([]*ateapi.ActorTemplate, string, error) {
				r, err := c.api.ListActorTemplates(ctx, &ateapi.ListActorTemplatesRequest{Atespace: name, Options: page(tok)})
				return r.GetActorTemplates(), r.GetNextPageToken(), err
			})
			if err != nil {
				fail("templates", fmt.Errorf("atespace %s: %w", name, err))
			}
			templates = append(templates, t...)
			g, err := listAll(ctx, func(tok string) ([]*ateapi.Tag, string, error) {
				r, err := c.api.ListTags(ctx, &ateapi.ListTagsRequest{Atespace: name, Options: page(tok)})
				return r.GetTags(), r.GetNextPageToken(), err
			})
			if err != nil {
				fail("tags", fmt.Errorf("atespace %s: %w", name, err))
			}
			tags = append(tags, g...)
		}
		s.Templates, s.Tags = toJSON(templates), toJSON(tags)
	})
	run(func() {
		// An empty atespace lists actors across all of them.
		actors, err := listAll(ctx, func(tok string) ([]*ateapi.Actor, string, error) {
			r, err := c.api.ListActors(ctx, &ateapi.ListActorsRequest{Options: page(tok)})
			return r.GetActors(), r.GetNextPageToken(), err
		})
		if err != nil {
			fail("actors", err)
		}
		s.Actors = toJSON(actors)
	})
	run(func() {
		workers, err := listAll(ctx, func(tok string) ([]*ateapi.Worker, string, error) {
			r, err := c.api.ListWorkers(ctx, &ateapi.ListWorkersRequest{Options: page(tok)})
			return r.GetWorkers(), r.GetNextPageToken(), err
		})
		if err != nil {
			fail("workers", err)
		}
		s.Workers = toJSON(workers)
	})
	run(func() {
		l, err := c.dyn.Resource(workerPoolsGVR).List(ctx, metav1.ListOptions{})
		if err != nil {
			fail("workerPools", err)
			return
		}
		s.WorkerPools = trimObjects(l.Items)
	})
	run(func() {
		l, err := c.dyn.Resource(sandboxConfigsGVR).List(ctx, metav1.ListOptions{})
		if err != nil {
			fail("sandboxConfigs", err)
			return
		}
		s.SandboxConfigs = trimObjects(l.Items)
	})
	run(func() {
		l, err := c.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			fail("nodes", err)
			return
		}
		for _, n := range l.Items {
			info := NodeInfo{Name: n.Name, KubeletVersion: n.Status.NodeInfo.KubeletVersion}
			for _, cond := range n.Status.Conditions {
				if cond.Type == corev1.NodeReady {
					info.Ready = cond.Status == corev1.ConditionTrue
				}
			}
			for _, a := range n.Status.Addresses {
				if a.Type == corev1.NodeInternalIP {
					info.InternalIP = a.Address
				}
			}
			s.Nodes = append(s.Nodes, info)
		}
	})
	run(func() {
		var pods []PodInfo
		for _, ns := range c.podNS {
			l, err := c.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
			if err != nil {
				fail("pods", fmt.Errorf("namespace %s: %w", ns, err))
				continue
			}
			for _, p := range l.Items {
				pods = append(pods, podInfo(&p))
			}
		}
		s.Pods = pods
	})
	wg.Wait()
	return s
}

func page(token string) *ateapi.ListOptions {
	return &ateapi.ListOptions{PageSize: 500, PageToken: token}
}

// listAll follows next_page_token until the server stops returning one.
func listAll[T any](ctx context.Context, call func(token string) ([]T, string, error)) ([]T, error) {
	var all []T
	token := ""
	for i := 0; i < 100; i++ {
		items, next, err := call(token)
		if err != nil {
			return all, err
		}
		all = append(all, items...)
		if next == "" || ctx.Err() != nil {
			return all, ctx.Err()
		}
		token = next
	}
	return all, fmt.Errorf("stopped after 100 pages")
}

func toJSON[T proto.Message](msgs []T) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(msgs))
	for _, m := range msgs {
		b, err := protojson.Marshal(m)
		if err != nil {
			continue
		}
		out = append(out, b)
	}
	return out
}

func trimObjects(items []unstructured.Unstructured) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		unstructured.RemoveNestedField(it.Object, "metadata", "managedFields")
		unstructured.RemoveNestedField(it.Object, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
		out = append(out, it.Object)
	}
	return out
}

func podInfo(p *corev1.Pod) PodInfo {
	info := PodInfo{
		Namespace: p.Namespace,
		Name:      p.Name,
		App:       p.Labels["app"],
		Phase:     string(p.Status.Phase),
		Total:     len(p.Spec.Containers),
		Node:      p.Spec.NodeName,
		Created:   p.CreationTimestamp.Time,
	}
	if info.App == "" {
		info.App = p.Labels["app.kubernetes.io/name"]
	}
	statuses := p.Status.ContainerStatuses
	// Native sidecars (init containers that restart always) count like kubectl counts them, so
	// ate-api-server with its objectstore sidecar shows 2/2.
	sidecars := map[string]bool{}
	for _, c := range p.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			sidecars[c.Name] = true
			info.Total++
		}
	}
	for _, cs := range p.Status.InitContainerStatuses {
		if sidecars[cs.Name] {
			statuses = append(statuses, cs)
		}
	}
	for _, cs := range statuses {
		if cs.Ready {
			info.Ready++
		}
		info.Restarts += cs.RestartCount
	}
	return info
}
