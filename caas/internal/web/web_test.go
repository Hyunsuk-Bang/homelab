package web

import (
	"context"
	"testing"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/proxmox"
)

func nodes3() []proxmox.Template {
	return []proxmox.Template{
		{Node: "lab01", VMID: 113, Version: "v1.34.3"},
		{Node: "lab02", VMID: 110, Version: "v1.34.3"},
		{Node: "lab03", VMID: 112, Version: "v1.34.3"},
	}
}

func TestSpreadWorkers(t *testing.T) {
	nodes := nodes3()
	sz := resolveSize(defaultSize)
	cases := map[int][]int32{
		4: {2, 1, 1}, // remainder to first nodes
		3: {1, 1, 1},
		1: {1, 0, 0}, // scale-down: pools persist with 0 so the MD isn't orphaned
		0: {0, 0, 0},
	}
	for count, want := range cases {
		got := spreadWorkers(nodes, nil, count, sz)
		if len(got) != len(nodes) {
			t.Fatalf("count=%d: got %d pools, want one per node (%d)", count, len(got), len(nodes))
		}
		for i, w := range got {
			if w.Replicas != want[i] {
				t.Errorf("count=%d pool[%s].Replicas = %d, want %d", count, w.Name, w.Replicas, want[i])
			}
			if w.SourceNode != nodes[i].Node || w.TemplateID != nodes[i].VMID {
				t.Errorf("count=%d pool[%d] node/template mismatch: %+v", count, i, w)
			}
		}
	}
}

func TestSpreadWorkersNoNodes(t *testing.T) {
	if got := spreadWorkers(nil, nil, 3, resolveSize(defaultSize)); got != nil {
		t.Errorf("expected nil with no node templates, got %+v", got)
	}
}

func TestSpreadWorkersKeepsExistingTemplates(t *testing.T) {
	existing := []caasv1alpha1.WorkerPool{
		{Name: "lab01", SourceNode: "lab01", TemplateID: 106, Replicas: 1},
		{Name: "lab02", SourceNode: "lab02", TemplateID: 107, Replicas: 1},
		{Name: "lab04", SourceNode: "lab04", TemplateID: 140, Replicas: 1}, // node lost its template
	}
	got := spreadWorkers(nodes3(), existing, 6, resolveSize(defaultSize))
	byNode := map[string]caasv1alpha1.WorkerPool{}
	for _, p := range got {
		byNode[p.SourceNode] = p
	}
	if len(got) != 4 {
		t.Fatalf("want 3 discovered + 1 retained pool, got %+v", got)
	}
	if byNode["lab01"].TemplateID != 106 || byNode["lab02"].TemplateID != 107 {
		t.Errorf("existing pools must keep their template: %+v", got)
	}
	if byNode["lab03"].TemplateID != 112 || byNode["lab03"].Replicas != 2 {
		t.Errorf("new node should use the discovered template: %+v", byNode["lab03"])
	}
	if byNode["lab04"].Replicas != 0 || byNode["lab04"].TemplateID != 140 {
		t.Errorf("pool on a node without a template should be kept at 0: %+v", byNode["lab04"])
	}
}

func TestStaticTemplatesAndResolveVersion(t *testing.T) {
	s := &Server{Templates: StaticTemplates{
		Nodes:    []NodeTemplate{{Node: "lab01", TemplateID: 106}, {Node: "lab02", TemplateID: 107}},
		Versions: []string{"v1.34.3", "v1.35.0"},
	}}
	v, nodes, err := s.resolveVersion(context.Background(), "v1.34.3")
	if err != nil || v != "v1.34.3" || len(nodes) != 2 || nodes[1].VMID != 107 {
		t.Fatalf("resolveVersion = %q %+v %v", v, nodes, err)
	}
	if v, _, _ := s.resolveVersion(context.Background(), "v9.9.9"); v != "v1.35.0" {
		t.Fatalf("unknown version should fall back to newest, got %q", v)
	}
	empty := &Server{Templates: StaticTemplates{}}
	if _, _, err := empty.resolveVersion(context.Background(), ""); err == nil {
		t.Fatal("expected error with no templates")
	}
}
