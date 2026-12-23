package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

func TestAPIClusters(t *testing.T) {
	ready := cluster("zeta", true)
	ready.Status.Phase = caasv1alpha1.PhaseReady
	ready.Status.Namespace = "caas-zeta"
	ready.Status.ControlPlaneEndpoint = "172.17.0.9:6443"
	ready.Status.ObservedWorkers = caasv1alpha1.ObservedWorkers{Desired: 3, Ready: 3}
	ready.Status.Allocation.VLAN = 31
	ready.Status.Conditions = []metav1.Condition{{Type: caasv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Ready"}}

	pending := cluster("alpha", false)
	pending.Status.Conditions = []metav1.Condition{{Type: caasv1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "Provisioning", Message: "waiting for the control plane"}}

	s := testServer(t, ready, pending)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/clusters", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	var body struct{ Clusters []apiCluster }
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Clusters) != 2 || body.Clusters[0].Name != "alpha" || body.Clusters[1].Name != "zeta" {
		t.Fatalf("want [alpha zeta] sorted by name, got %+v", body.Clusters)
	}

	a, z := body.Clusters[0], body.Clusters[1]
	if a.Ready || a.Message != "waiting for the control plane" || a.ManagedBy != "gitops" {
		t.Errorf("alpha: %+v", a)
	}
	if a.Kubeconfig != "" {
		t.Errorf("alpha has no namespace yet, so no kubeconfig path; got %q", a.Kubeconfig)
	}
	if !z.Ready || z.Message != "" || z.ManagedBy != "ui" || z.VLAN != 31 || z.Workers != (apiWorkers{Desired: 3, Ready: 3}) {
		t.Errorf("zeta: %+v", z)
	}
	if z.Kubeconfig != "/clusters/caas-system/zeta/kubeconfig" {
		t.Errorf("zeta kubeconfig path %q", z.Kubeconfig)
	}
}
