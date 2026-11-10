package web

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

func sampleCluster(name, phase string, vlan int, conds map[string]metav1.ConditionStatus, ui bool) caasv1alpha1.TenantCluster {
	tc := caasv1alpha1.TenantCluster{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "default", CreationTimestamp: metav1.NewTime(time.Now().Add(-3 * time.Hour)),
	}}
	if ui {
		tc.Labels = map[string]string{caasv1alpha1.LabelManagedBy: caasv1alpha1.ManagedByUI}
	}
	tc.Spec.KubernetesVersion = "v1.34.3"
	tc.Spec.Workers = []caasv1alpha1.WorkerPool{
		{Name: "lab01", SourceNode: "lab01", TemplateID: 113, Replicas: 2, Cores: 4, MemoryMiB: 16384, DiskGiB: 100},
		{Name: "lab02", SourceNode: "lab02", TemplateID: 110, Replicas: 1, Cores: 4, MemoryMiB: 16384, DiskGiB: 100},
		{Name: "lab03", SourceNode: "lab03", TemplateID: 112, Replicas: 0, Cores: 4, MemoryMiB: 16384, DiskGiB: 100},
	}
	tc.Status.Phase = phase
	if vlan > 0 {
		tc.Status.Allocation = caasv1alpha1.Allocation{VLAN: vlan, NodeSubnet: "10.100.0.0/24", Gateway: "10.100.0.1",
			HostRange: "10.100.0.10-10.100.0.250", PodCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/16"}
		tc.Status.ControlPlaneEndpoint = "172.17.0.3:6443"
		tc.Status.Namespace = name
	}
	tc.Status.ObservedWorkers = caasv1alpha1.ObservedWorkers{Desired: 3, Ready: 1}
	for _, sc := range stageConds {
		if st, ok := conds[sc.cond]; ok {
			reason := "Reconciled"
			if st == metav1.ConditionFalse && sc.cond == caasv1alpha1.ConditionNetworkReady && phase == "Failed" {
				reason = "EnsureFailed"
			}
			tc.Status.Conditions = append(tc.Status.Conditions, metav1.Condition{
				Type: sc.cond, Status: st, Reason: reason, Message: sc.name + " message"})
		}
	}
	return tc
}

func TestTemplatesRender(t *testing.T) {
	s, err := NewServer(nil, ":0", "default", StaticTemplates{})
	if err != nil {
		t.Fatal(err)
	}
	T, F := metav1.ConditionTrue, metav1.ConditionFalse
	ready := sampleCluster("vlan40", "Ready", 40, map[string]metav1.ConditionStatus{
		caasv1alpha1.ConditionNetworkReady: T, caasv1alpha1.ConditionControlPlaneReady: T,
		caasv1alpha1.ConditionWorkersReady: T, caasv1alpha1.ConditionCNIReady: T}, false)
	busy := sampleCluster("team-blue", "Provisioning", 31, map[string]metav1.ConditionStatus{
		caasv1alpha1.ConditionNetworkReady: T, caasv1alpha1.ConditionControlPlaneReady: T,
		caasv1alpha1.ConditionWorkersReady: F, caasv1alpha1.ConditionCNIReady: F}, true)
	failed := sampleCluster("broken", "Failed", 32, map[string]metav1.ConditionStatus{
		caasv1alpha1.ConditionNetworkReady: F}, true)
	fresh := sampleCluster("just-created", "", 0, nil, true)

	pages := map[string]struct {
		name string
		data any
	}{
		"list.html":   {"list.html", listView{Clusters: []caasv1alpha1.TenantCluster{busy, failed, fresh, ready}, Sizes: machineSizes, DefaultSize: defaultSize, KubernetesVersions: []string{"v1.34.3"}, Namespace: "default"}},
		"empty.html":  {"list.html", listView{Sizes: machineSizes, DefaultSize: defaultSize, TemplateError: "no worker templates found on Proxmox (tag them caas-k8s-<version>)"}},
		"detail.html": {"detail.html", detailView{Cluster: busy, DesiredWorkers: 3}},
		"gitops.html": {"detail.html", detailView{Cluster: ready, DesiredWorkers: 3}},
		"error.html":  {"error.html", errorView{Code: 404, Title: "Cluster not found", Message: "It may have been deleted."}},
	}
	out := os.Getenv("WEB_PREVIEW_DIR")
	for file, p := range pages {
		var buf bytes.Buffer
		if err := s.tmpl.ExecuteTemplate(&buf, p.name, p.data); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if out != "" {
			if err := os.WriteFile(filepath.Join(out, file), buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if file == "detail.html" && strings.Count(buf.String(), `class="vm"`) != 3 {
			t.Errorf("detail: want 3 VM squares (2+1+0)")
		}
	}

	st := stages(busy)
	if st[1].State != "done" || st[2].State != "active" || st[3].State != "pending" {
		t.Errorf("busy stages = %+v", st)
	}
	if st := stages(failed); st[0].State != "failed" || st[1].State != "pending" {
		t.Errorf("failed stages = %+v", st)
	}
}
