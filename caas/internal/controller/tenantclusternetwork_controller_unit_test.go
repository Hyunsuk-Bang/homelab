/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package controller

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/allocator"
	"github.com/hbang/caas/internal/network"
)

type fakeProvider struct {
	ensured, deleted []int
	deleteErr        error
}

func (f *fakeProvider) Name() string { return "fake" }
func (f *fakeProvider) EnsureNetwork(_ context.Context, s network.Spec) (network.Status, error) {
	f.ensured = append(f.ensured, s.VLAN)
	return network.Status{Ready: true, Message: "ok", ResourceRefs: map[string]string{"networkId": "n1"}}, nil
}
func (f *fakeProvider) DeleteNetwork(_ context.Context, r network.Spec) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, r.VLAN)
	return nil
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := caasv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func newFakeClient(t *testing.T, objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).
		WithStatusSubresource(&caasv1alpha1.TenantClusterNetwork{}, &caasv1alpha1.TenantCluster{}).Build()
}

func testNetCfg() allocator.Config {
	return allocator.Config{
		VLANStart: 30, VLANEnd: 33,
		NodeSupernet: netip.MustParsePrefix("10.100.0.0/16"), SubnetPrefix: 24,
		GatewayOffset: 1, HostStart: 10, HostEnd: 199, LBStart: 200, LBEnd: 250,
		Pods: "10.244.0.0/16", Services: "10.96.0.0/16", ControlPlaneVIPPool: "172.17.0.0/16",
	}
}

func tcnFor(name string, vlan int, subnet string, age time.Duration) *caasv1alpha1.TenantClusterNetwork {
	ref := caasv1alpha1.ClusterReference{Namespace: "default", Name: name}
	spec := allocator.Build(testNetCfg(), ref, vlan, netip.MustParsePrefix(subnet))
	return &caasv1alpha1.TenantClusterNetwork{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(time.Now().Add(-age))},
		Spec:       spec,
	}
}

func reconcileNet(t *testing.T, r *TenantClusterNetworkReconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
		t.Fatalf("reconcile %s: %v", name, err)
	}
}

func getNet(t *testing.T, c client.Client, name string) *caasv1alpha1.TenantClusterNetwork {
	t.Helper()
	tcn := &caasv1alpha1.TenantClusterNetwork{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, tcn); err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return tcn
}

func TestNetworkReconcileProvisions(t *testing.T) {
	c := newFakeClient(t, tcnFor("a", 30, "10.100.0.0/24", time.Hour))
	p := &fakeProvider{}
	r := &TenantClusterNetworkReconciler{Client: c, Provider: p}

	reconcileNet(t, r, "a")
	tcn := getNet(t, c, "a")
	if tcn.Status.Phase != caasv1alpha1.NetworkPhaseReady || tcn.Status.ResourceRefs["networkId"] != "n1" || tcn.Status.Provider != "fake" {
		t.Fatalf("unexpected status %+v", tcn.Status)
	}
	if len(tcn.Finalizers) != 1 || len(p.ensured) != 1 || p.ensured[0] != 30 {
		t.Fatalf("finalizers=%v ensured=%v", tcn.Finalizers, p.ensured)
	}
}

func TestNetworkReconcileConflictNewerLoses(t *testing.T) {
	c := newFakeClient(t,
		tcnFor("a-old", 30, "10.100.0.0/24", 2*time.Hour),
		tcnFor("b-new", 30, "10.100.1.0/24", time.Hour), // fake client drops timestamps; name breaks the tie
	)
	p := &fakeProvider{}
	r := &TenantClusterNetworkReconciler{Client: c, Provider: p}
	reconcileNet(t, r, "a-old")
	reconcileNet(t, r, "b-new")

	if !meta.IsStatusConditionTrue(getNet(t, c, "b-new").Status.Conditions, caasv1alpha1.NetworkConditionConflict) {
		t.Fatal("newer network not marked Conflict")
	}
	if meta.IsStatusConditionTrue(getNet(t, c, "a-old").Status.Conditions, caasv1alpha1.NetworkConditionConflict) {
		t.Fatal("older network marked Conflict")
	}
	if len(p.ensured) != 1 {
		t.Fatalf("conflicting network was provisioned: %v", p.ensured)
	}

	if err := c.Delete(context.Background(), getNet(t, c, "b-new")); err != nil {
		t.Fatal(err)
	}
	reconcileNet(t, r, "b-new")
	if len(p.deleted) != 0 {
		t.Fatalf("deleting a conflicting network called DeleteNetwork: %v", p.deleted)
	}
}

func TestNetworkReconcileInvalidSpec(t *testing.T) {
	bad := tcnFor("a", 30, "10.100.0.0/24", time.Hour)
	bad.Spec.Gateway = "192.168.1.1"
	c := newFakeClient(t, bad)
	p := &fakeProvider{}
	reconcileNet(t, &TenantClusterNetworkReconciler{Client: c, Provider: p}, "a")
	if getNet(t, c, "a").Status.Phase != caasv1alpha1.NetworkPhaseFailed || len(p.ensured) != 0 {
		t.Fatal("invalid spec was provisioned")
	}
}

func TestNetworkReconcileDelete(t *testing.T) {
	c := newFakeClient(t, tcnFor("a", 30, "10.100.0.0/24", time.Hour))
	p := &fakeProvider{deleteErr: errors.New("unifi down")}
	r := &TenantClusterNetworkReconciler{Client: c, Provider: p}
	reconcileNet(t, r, "a")
	if err := c.Delete(context.Background(), getNet(t, c, "a")); err != nil {
		t.Fatal(err)
	}

	reconcileNet(t, r, "a")
	if tcn := getNet(t, c, "a"); len(tcn.Finalizers) != 1 || tcn.Status.Phase != caasv1alpha1.NetworkPhaseDeleting {
		t.Fatalf("finalizer released despite failed delete: %+v", tcn.Status)
	}

	p.deleteErr = nil
	reconcileNet(t, r, "a")
	if err := c.Get(context.Background(), types.NamespacedName{Name: "a"}, &caasv1alpha1.TenantClusterNetwork{}); err == nil {
		t.Fatal("network still present after successful delete")
	}
	if len(p.deleted) != 1 || p.deleted[0] != 30 {
		t.Fatalf("deleted=%v", p.deleted)
	}
}

func testCluster(name string) *caasv1alpha1.TenantCluster {
	return &caasv1alpha1.TenantCluster{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
}

func TestEnsureNetworkGenerates(t *testing.T) {
	c := newFakeClient(t, tcnFor("other", 30, "10.100.0.0/24", time.Hour))
	r := &TenantClusterReconciler{Client: c, Network: testNetCfg()}
	tc := testCluster("demo")

	tcn, err := r.ensureNetwork(context.Background(), tc)
	if err != nil {
		t.Fatal(err)
	}
	if tcn.Name != "demo" || tcn.Spec.VLAN != 31 || tcn.Spec.NodeSubnet != "10.100.1.0/24" ||
		tcn.Spec.ClusterRef.Name != "demo" || tcn.Labels[caasv1alpha1.LabelCluster] != "demo" {
		t.Fatalf("unexpected network %+v", tcn)
	}
	again, err := r.ensureNetwork(context.Background(), tc)
	if err != nil || again.Spec.VLAN != 31 {
		t.Fatalf("second ensure: %+v %v", again, err)
	}
}

func TestEnsureNetworkPinned(t *testing.T) {
	c := newFakeClient(t)
	r := &TenantClusterReconciler{Client: c, Network: testNetCfg()}
	tc := testCluster("demo")
	tc.Spec.Network = &caasv1alpha1.NetworkPin{VLAN: 1234, NodeSubnet: "10.50.0.0/24"}
	tcn, err := r.ensureNetwork(context.Background(), tc)
	if err != nil {
		t.Fatal(err)
	}
	if tcn.Spec.VLAN != 1234 || tcn.Spec.NodeSubnet != "10.50.0.0/24" || tcn.Spec.Gateway != "10.50.0.1" {
		t.Fatalf("pins not honoured: %+v", tcn.Spec)
	}
}

func TestEnsureNetworkLegacy(t *testing.T) {
	c := newFakeClient(t)
	r := &TenantClusterReconciler{Client: c, Network: testNetCfg()}
	tc := testCluster("legacy")
	tc.Status.Allocation = caasv1alpha1.Allocation{
		VLAN: 30, NodeSubnet: "10.30.0.0/24", Gateway: "10.30.0.1",
		HostRange: "10.30.0.10-10.30.0.250", PodCIDR: "10.244.0.0/16", ServiceCIDR: "10.96.0.0/16",
	}
	tcn, err := r.ensureNetwork(context.Background(), tc)
	if err != nil {
		t.Fatal(err)
	}
	if tcn.Spec.VLAN != 30 || tcn.Spec.NodeSubnet != "10.30.0.0/24" || tcn.Spec.HostRange.Start != "10.30.0.10" {
		t.Fatalf("legacy addressing not preserved: %+v", tcn.Spec)
	}
}

func TestEnsureNetworkRefusesForeign(t *testing.T) {
	foreign := tcnFor("demo", 30, "10.100.0.0/24", time.Hour)
	foreign.Spec.ClusterRef.Namespace = "team-b"
	c := newFakeClient(t, foreign)
	r := &TenantClusterReconciler{Client: c, Network: testNetCfg()}
	if _, err := r.ensureNetwork(context.Background(), testCluster("demo")); err == nil || !strings.Contains(err.Error(), "belongs to") {
		t.Fatalf("expected ownership error, got %v", err)
	}
	gone, err := r.deleteNetwork(context.Background(), testCluster("demo"))
	if err != nil || !gone {
		t.Fatalf("deleteNetwork on foreign network: gone=%v err=%v", gone, err)
	}
	getNet(t, c, "demo")
}

func TestDeleteNetworkWaitsForFinalizer(t *testing.T) {
	tcn := tcnFor("demo", 30, "10.100.0.0/24", time.Hour)
	tcn.Finalizers = []string{networkFinalizer}
	c := newFakeClient(t, tcn)
	r := &TenantClusterReconciler{Client: c, Network: testNetCfg()}

	gone, err := r.deleteNetwork(context.Background(), testCluster("demo"))
	if err != nil || gone {
		t.Fatalf("first call: gone=%v err=%v (want false, nil)", gone, err)
	}
	if getNet(t, c, "demo").DeletionTimestamp.IsZero() {
		t.Fatal("network not marked for deletion")
	}
}

func testNetCfgGinkgo() allocator.Config { return testNetCfg() }
