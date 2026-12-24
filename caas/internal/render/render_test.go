/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package render

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

func TestWorkersWiring(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	tc.Spec.Workers = []caasv1alpha1.WorkerPool{
		{Name: "lab01"},
		{Name: "lab02"},
	}

	objs := Workers(tc, caasv1alpha1.TenantClusterNetworkSpec{}, StorageNetwork{})

	var kct int
	for _, o := range objs {
		switch o.GetKind() {
		case "KubeadmConfigTemplate":
			kct++
			if o.GetName() != "demo-worker" {
				t.Errorf("KubeadmConfigTemplate name = %q, want demo-worker", o.GetName())
			}
		case "MachineDeployment":
			ref, _, _ := unstructuredNested(o.Object, "spec", "template", "spec", "bootstrap", "configRef")
			if ref["name"] != "demo-worker" {
				t.Errorf("MachineDeployment %s configRef = %v, want demo-worker", o.GetName(), ref["name"])
			}
		}
	}
	if kct != 1 {
		t.Errorf("expected exactly one shared KubeadmConfigTemplate, got %d", kct)
	}
}

func unstructuredNested(m map[string]any, keys ...string) (map[string]any, bool, error) {
	cur := m
	for _, k := range keys {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return nil, false, nil
		}
		cur = next
	}
	return cur, true, nil
}

func TestClusterLabels(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	tc.Labels = map[string]string{
		"env":                          "dev",
		"app.kubernetes.io/instance":   "tenants",
		caasv1alpha1.LabelManagedBy:    caasv1alpha1.ManagedByUI,
		"argocd.argoproj.io/something": "x",
	}
	got := Cluster(tc, caasv1alpha1.TenantClusterNetworkSpec{}).GetLabels()
	want := map[string]string{"env": "dev", caasv1alpha1.LabelCluster: "demo"}
	if len(got) != len(want) {
		t.Fatalf("Cluster labels = %v; want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("Cluster label %q = %q; want %q", k, got[k], v)
		}
	}
}

// Every CAPI kind is rendered as v1beta2 (v1beta1 goes away in CAPI v1.16).
func TestCAPIKindsAreV1beta2(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	tc.Spec.Workers = []caasv1alpha1.WorkerPool{{Name: "lab01"}}
	net := caasv1alpha1.TenantClusterNetworkSpec{}
	objs := append([]*unstructured.Unstructured{Cluster(tc, net)}, Workers(tc, net, StorageNetwork{})...)
	objs = append(objs, Base(tc)...)
	want := map[string]string{
		"Cluster":               "cluster.x-k8s.io/v1beta2",
		"MachineDeployment":     "cluster.x-k8s.io/v1beta2",
		"KubeadmConfigTemplate": "bootstrap.cluster.x-k8s.io/v1beta2",
		"ClusterResourceSet":    "addons.cluster.x-k8s.io/v1beta2",
	}
	seen := map[string]bool{}
	for _, o := range objs {
		if v, ok := want[o.GetKind()]; ok {
			seen[o.GetKind()] = true
			if o.GetAPIVersion() != v {
				t.Errorf("%s %s apiVersion = %q; want %q", o.GetKind(), o.GetName(), o.GetAPIVersion(), v)
			}
		}
		if o.GetKind() == "MachineDeployment" {
			for ref, path := range map[string][]string{
				"bootstrap.cluster.x-k8s.io":      {"spec", "template", "spec", "bootstrap", "configRef"},
				"infrastructure.cluster.x-k8s.io": {"spec", "template", "spec", "infrastructureRef"},
			} {
				r, _, _ := unstructuredNested(o.Object, path...)
				if r["apiGroup"] != ref {
					t.Errorf("MachineDeployment %s = %v; want apiGroup %s", strings.Join(path, "."), r, ref)
				}
				if _, ok := r["apiVersion"]; ok {
					t.Errorf("MachineDeployment %s has apiVersion; v1beta2 refs carry only apiGroup, kind and name", strings.Join(path, "."))
				}
			}
		}
	}
	for k := range want {
		if !seen[k] {
			t.Errorf("no %s rendered", k)
		}
	}
}

// The Cluster is applied as v1beta2 with group-only refs: any version in a ref made every apply
// raise the generation (see Cluster).
func TestClusterIsV1beta2WithGroupRefs(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	c := Cluster(tc, caasv1alpha1.TenantClusterNetworkSpec{Pods: "10.244.0.0/16", Services: "10.96.0.0/16"})
	if c.GetAPIVersion() != "cluster.x-k8s.io/v1beta2" {
		t.Fatalf("Cluster apiVersion = %q; want cluster.x-k8s.io/v1beta2", c.GetAPIVersion())
	}
	for ref, group := range map[string]string{
		"controlPlaneRef":   "controlplane.cluster.x-k8s.io",
		"infrastructureRef": "infrastructure.cluster.x-k8s.io",
	} {
		r, _, _ := unstructuredNested(c.Object, "spec", ref)
		if r["apiGroup"] != group || r["name"] != "demo" {
			t.Errorf("%s = %v; want apiGroup %s, name demo", ref, r, group)
		}
		for _, k := range []string{"apiVersion", "namespace"} {
			if _, ok := r[k]; ok {
				t.Errorf("%s has %q; v1beta2 refs carry only apiGroup, kind and name", ref, k)
			}
		}
	}
}

func TestCNISelectsOnlyItsCluster(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	hcp := CNI(tc, caasv1alpha1.TenantClusterNetworkSpec{Pods: "10.244.0.0/16"}, "172.17.0.5", 6443)

	if hcp.GetNamespace() != ClusterNamespace(tc) || hcp.GetName() != CNIName(tc) {
		t.Errorf("HelmChartProxy = %s/%s", hcp.GetNamespace(), hcp.GetName())
	}
	sel, _, _ := unstructured.NestedStringMap(hcp.Object, "spec", "clusterSelector", "matchLabels")
	if len(sel) != 1 || sel[caasv1alpha1.LabelCluster] != "demo" {
		t.Errorf("clusterSelector = %v; want only %s=demo", sel, caasv1alpha1.LabelCluster)
	}
	if Cluster(tc, caasv1alpha1.TenantClusterNetworkSpec{}).GetLabels()[caasv1alpha1.LabelCluster] != "demo" {
		t.Error("Cluster doesn't carry the label the HelmChartProxy selects on")
	}
	vals, _, _ := unstructured.NestedString(hcp.Object, "spec", "valuesTemplate")
	if !strings.Contains(vals, `"10.244.0.0/16"`) {
		t.Errorf("valuesTemplate missing pod CIDR:\n%s", vals)
	}
}

func TestNetworkFieldsFromTenantClusterNetwork(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	tc.Spec.Workers = []caasv1alpha1.WorkerPool{{Name: "lab01"}}
	net := caasv1alpha1.TenantClusterNetworkSpec{
		VLAN: 300, NodeSubnet: "10.100.4.0/23", Gateway: "10.100.4.1",
		HostRange: caasv1alpha1.IPRange{Start: "10.100.4.10", End: "10.100.5.200"},
		DNS:       []string{"9.9.9.9"},
	}

	pc := InfraCluster(tc, net, "172.17.0.5", 6443)
	ipv4, _, _ := unstructured.NestedMap(pc.Object, "spec", "ipv4Config")
	if ipv4["gateway"] != "10.100.4.1" || ipv4["prefix"] != int64(23) {
		t.Errorf("ipv4Config = %v", ipv4)
	}
	if addrs, _ := ipv4["addresses"].([]any); len(addrs) != 1 || addrs[0] != "10.100.4.10-10.100.5.200" {
		t.Errorf("addresses = %v", ipv4["addresses"])
	}
	if dns, _, _ := unstructured.NestedStringSlice(pc.Object, "spec", "dnsServers"); len(dns) != 1 || dns[0] != "9.9.9.9" {
		t.Errorf("dnsServers = %v", dns)
	}

	for _, o := range Workers(tc, net, StorageNetwork{}) {
		if o.GetKind() != "ProxmoxMachineTemplate" {
			continue
		}
		vlan, _, _ := unstructured.NestedInt64(o.Object, "spec", "template", "spec", "network", "default", "vlan")
		if vlan != 300 {
			t.Errorf("worker NIC vlan = %d, want 300", vlan)
		}
	}
}

func TestCiliumReplacesKubeProxy(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	tc.Spec.CNI.Type = "cilium"

	addons, _, _ := unstructured.NestedMap(ControlPlane(tc, "").Object, "spec", "addons")
	if _, ok := addons["kubeProxy"]; ok {
		t.Errorf("kubeProxy addon rendered alongside Cilium: %v", addons)
	}
	if _, ok := addons["coreDNS"]; !ok {
		t.Errorf("coreDNS addon missing: %v", addons)
	}

	vals, _, _ := unstructured.NestedString(CNI(tc, caasv1alpha1.TenantClusterNetworkSpec{Pods: "10.244.0.0/16"}, "172.17.0.5", 6443).Object, "spec", "valuesTemplate")
	for _, want := range []string{"kubeProxyReplacement: true", `k8sServiceHost: "172.17.0.5"`, "k8sServicePort: 6443", "l2announcements:\n  enabled: true"} {
		if !strings.Contains(vals, want) {
			t.Errorf("valuesTemplate missing %q:\n%s", want, vals)
		}
	}

	tc.Spec.CNI.Type = "none"
	addons, _, _ = unstructured.NestedMap(ControlPlane(tc, "").Object, "spec", "addons")
	if _, ok := addons["kubeProxy"]; !ok {
		t.Errorf("kubeProxy addon missing without a CNI: %v", addons)
	}
}

func TestLoadBalancer(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	net := caasv1alpha1.TenantClusterNetworkSpec{
		LoadBalancerRange: &caasv1alpha1.IPRange{Start: "10.100.0.200", End: "10.100.0.250"},
	}

	objs := LoadBalancer(tc, net)
	if len(objs) != 2 || objs[0].GetKind() != "ConfigMap" || objs[1].GetKind() != "ClusterResourceSet" {
		t.Fatalf("LoadBalancer objects = %v", objs)
	}
	cm, crs := objs[0], objs[1]
	if ns := ClusterNamespace(tc); cm.GetNamespace() != ns || crs.GetNamespace() != ns {
		t.Errorf("namespaces = %s, %s", cm.GetNamespace(), crs.GetNamespace())
	}
	data, _, _ := unstructured.NestedString(cm.Object, "data", "cilium-lb.yaml")
	for _, want := range []string{"kind: CiliumLoadBalancerIPPool", `start: "10.100.0.200"`, `stop: "10.100.0.250"`, "kind: CiliumL2AnnouncementPolicy", "loadBalancerIPs: true"} {
		if !strings.Contains(data, want) {
			t.Errorf("ConfigMap missing %q:\n%s", want, data)
		}
	}
	sel, _, _ := unstructured.NestedStringMap(crs.Object, "spec", "clusterSelector", "matchLabels")
	if len(sel) != 1 || sel[caasv1alpha1.LabelCluster] != "demo" {
		t.Errorf("clusterSelector = %v", sel)
	}
	res, _, _ := unstructured.NestedSlice(crs.Object, "spec", "resources")
	if len(res) != 1 || res[0].(map[string]any)["name"] != cm.GetName() {
		t.Errorf("resources = %v; want the ConfigMap %s", res, cm.GetName())
	}
	if strat, _, _ := unstructured.NestedString(crs.Object, "spec", "strategy"); strat != "Reconcile" {
		t.Errorf("strategy = %q", strat)
	}

	if LoadBalancer(tc, caasv1alpha1.TenantClusterNetworkSpec{}) != nil {
		t.Error("objects rendered without an LB range")
	}
	tc.Spec.CNI.Type = "none"
	if LoadBalancer(tc, net) != nil {
		t.Error("objects rendered without Cilium")
	}
}

func TestBaseGrantsKubeletAPI(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	objs := Base(tc)
	if len(objs) != 2 || objs[0].GetKind() != "ConfigMap" || objs[1].GetKind() != "ClusterResourceSet" {
		t.Fatalf("Base objects = %v", objs)
	}
	data, _, _ := unstructured.NestedString(objs[0].Object, "data", "base.yaml")
	for _, want := range []string{"kind: ClusterRoleBinding", "name: system:kubelet-api-admin", "name: kube-apiserver-kubelet-client"} {
		if !strings.Contains(data, want) {
			t.Errorf("base manifest missing %q", want)
		}
	}
	if objs[0].GetName() != BaseName(tc) || objs[0].GetName() == LoadBalancerName(tc) {
		t.Errorf("base ConfigMap name %q", objs[0].GetName())
	}
}

func TestKonnectivityAlwaysOn(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	port, found, _ := unstructured.NestedInt64(ControlPlane(tc, "").Object, "spec", "addons", "konnectivity", "server", "port")
	if !found || port != KonnectivityPort {
		t.Fatalf("konnectivity server port = %d (found %v)", port, found)
	}
	mode, _, _ := unstructured.NestedString(ControlPlane(tc, "").Object, "spec", "addons", "konnectivity", "agent", "mode")
	if mode != "DaemonSet" {
		t.Errorf("agent mode = %q", mode)
	}
}

func TestMetricsAddons(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "konn"
	net := caasv1alpha1.TenantClusterNetworkSpec{NodeSubnet: "10.100.2.0/24"}
	if _, found, _ := unstructured.NestedSlice(kubeadmConfigTemplate(tc, false).Object, "spec", "template", "spec", "files"); !found {
		t.Fatal("kubelet serving patch not rendered")
	}

	objs := MetricsAddons(tc, net)
	if len(objs) != 2 || objs[0].GetName() != "konn-kubelet-csr-approver" || objs[1].GetName() != MetricsServerName(tc) {
		t.Fatalf("add-ons = %v", objs)
	}
	vals, _, _ := unstructured.NestedString(objs[0].Object, "spec", "valuesTemplate")
	for _, want := range []string{"providerRegex: ^konn-worker-.+$", `- "10.100.2.0/24"`, "bypassDnsResolution: true"} {
		if !strings.Contains(vals, want) {
			t.Errorf("approver values missing %q:\n%s", want, vals)
		}
	}
	if sel, _, _ := unstructured.NestedStringMap(objs[1].Object, "spec", "clusterSelector", "matchLabels"); sel[caasv1alpha1.LabelCluster] != "konn" {
		t.Errorf("metrics-server selector = %v", sel)
	}

	kct := kubeadmConfigTemplate(tc, false)
	dir, _, _ := unstructured.NestedString(kct.Object, "spec", "template", "spec", "joinConfiguration", "patches", "directory")
	files, _, _ := unstructured.NestedSlice(kct.Object, "spec", "template", "spec", "files")
	if dir != "/etc/kubeadm/patches" || len(files) != 1 {
		t.Fatalf("patch dir %q, files %v", dir, files)
	}
	f := files[0].(map[string]any)
	if f["path"] != "/etc/kubeadm/patches/kubeletconfiguration+merge.yaml" || f["content"] != "serverTLSBootstrap: true\n" {
		t.Errorf("patch file = %v", f)
	}
	args, _, _ := unstructured.NestedSlice(kct.Object, "spec", "template", "spec", "joinConfiguration", "nodeRegistration", "kubeletExtraArgs")
	got := map[string]any{}
	for _, a := range args {
		m := a.(map[string]any)
		got[m["name"].(string)] = m["value"]
	}
	if got["provider-id"] == nil || got["provider-id"] == "" || got["feature-gates"] == nil {
		t.Errorf("kubeletExtraArgs = %v; want provider-id and feature-gates as name/value pairs", args)
	}
}

// v1beta2 rejects an empty users list: without SSH keys the field must be absent.
func TestKubeadmConfigTemplateUsers(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	if _, ok, _ := unstructured.NestedFieldNoCopy(kubeadmConfigTemplate(tc, false).Object, "spec", "template", "spec", "users"); ok {
		t.Error("users set without SSH keys; v1beta2 rejects an empty list")
	}
	tc.Spec.SSHAuthorizedKeys = []string{"ssh-ed25519 AAAA test"}
	users, _, _ := unstructured.NestedSlice(kubeadmConfigTemplate(tc, false).Object, "spec", "template", "spec", "users")
	if len(users) != 1 || users[0].(map[string]any)["name"] != "root" {
		t.Errorf("users = %v; want one root user with the keys", users)
	}
}

func TestClusterNamespace(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "monitoring"
	if got := ClusterNamespace(tc); got != "cluster-monitoring" {
		t.Errorf("new cluster: got %q, want cluster-monitoring", got)
	}
	// A cluster keeps the namespace it already has, including pre-prefix ones named after it.
	tc.Status.Namespace = "monitoring"
	if got := ClusterNamespace(tc); got != "monitoring" {
		t.Errorf("recorded namespace: got %q, want monitoring", got)
	}
}

func TestControlPlaneDNSName(t *testing.T) {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "hbang"

	network, _, _ := unstructured.NestedMap(ControlPlane(tc, "").Object, "spec", "network")
	if len(network) != 1 || network["serviceType"] != "LoadBalancer" {
		t.Errorf("without a domain the network must be only serviceType LoadBalancer, got %v", network)
	}

	cp := ControlPlane(tc, "hbanglab.com").Object
	sans, _, _ := unstructured.NestedStringSlice(cp, "spec", "network", "certSANs")
	if len(sans) != 1 || sans[0] != "api-hbang.hbanglab.com" {
		t.Errorf("certSANs = %v, want [api-hbang.hbanglab.com]", sans)
	}
	annotations, _, _ := unstructured.NestedStringMap(cp, "spec", "network", "serviceAnnotations")
	if got := annotations["external-dns.kubernetes.io/hostname"]; got != "api-hbang.hbanglab.com" || len(annotations) != 1 {
		t.Errorf("serviceAnnotations = %v, want only the ExternalDNS hostname api-hbang.hbanglab.com", annotations)
	}
	if typ, _, _ := unstructured.NestedString(cp, "spec", "network", "serviceType"); typ != "LoadBalancer" {
		t.Errorf("serviceType = %q, want LoadBalancer", typ)
	}
}

func storageTenant(storage bool) *caasv1alpha1.TenantCluster {
	tc := &caasv1alpha1.TenantCluster{}
	tc.Name = "demo"
	tc.Spec.StorageNetwork = storage
	tc.Spec.Workers = []caasv1alpha1.WorkerPool{{Name: "lab01", SourceNode: "lab01", TemplateID: 100, Cores: 4}}
	return tc
}

var testStorage = StorageNetwork{VLAN: 50, IPPool: "caas-storage"}

// Tenants without spec.storageNetwork must render exactly as before the storage network existed,
// whether or not the operator offers one: any change would replace their workers.
func TestWorkersUnchangedWithoutStorageNetwork(t *testing.T) {
	net := caasv1alpha1.TenantClusterNetworkSpec{VLAN: 30}
	want := Workers(storageTenant(false), net, StorageNetwork{})
	for name, tc := range map[string]*caasv1alpha1.TenantCluster{
		"tenant without storageNetwork": storageTenant(false),
		"operator without one":          storageTenant(true),
	} {
		storage := testStorage
		if name == "operator without one" {
			storage = StorageNetwork{}
		}
		got := Workers(tc, net, storage)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: workers differ from the plain render", name)
		}
	}
	for _, o := range want {
		if strings.Contains(o.GetName(), "-worker-lab01-") || strings.HasPrefix(o.GetName(), "demo-worker-") && o.GetKind() == "KubeadmConfigTemplate" {
			t.Errorf("%s %s has a hash suffix without a storage network", o.GetKind(), o.GetName())
		}
	}
}

func TestWorkersStorageNetwork(t *testing.T) {
	objs := Workers(storageTenant(true), caasv1alpha1.TenantClusterNetworkSpec{VLAN: 30}, testStorage)
	byKind := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		byKind[o.GetKind()] = o
	}
	kct, pmt, md := byKind["KubeadmConfigTemplate"], byKind["ProxmoxMachineTemplate"], byKind["MachineDeployment"]

	if !regexp.MustCompile(`^demo-worker-[0-9a-f]{8}$`).MatchString(kct.GetName()) {
		t.Errorf("KubeadmConfigTemplate name = %q, want demo-worker-<hash>", kct.GetName())
	}
	if !regexp.MustCompile(`^demo-worker-lab01-[0-9a-f]{8}$`).MatchString(pmt.GetName()) {
		t.Errorf("ProxmoxMachineTemplate name = %q, want demo-worker-lab01-<hash>", pmt.GetName())
	}
	if md.GetName() != "demo-worker-lab01" {
		t.Errorf("MachineDeployment name = %q; it must keep its name so the rollout replaces its machines", md.GetName())
	}
	cfg, _, _ := unstructured.NestedString(md.Object, "spec", "template", "spec", "bootstrap", "configRef", "name")
	infra, _, _ := unstructured.NestedString(md.Object, "spec", "template", "spec", "infrastructureRef", "name")
	if cfg != kct.GetName() || infra != pmt.GetName() {
		t.Errorf("MachineDeployment refs = %q, %q; want %q, %q", cfg, infra, kct.GetName(), pmt.GetName())
	}

	devs, _, _ := unstructured.NestedSlice(pmt.Object, "spec", "template", "spec", "network", "additionalDevices")
	if len(devs) != 1 {
		t.Fatalf("additionalDevices = %v, want one storage NIC", devs)
	}
	dev := devs[0].(map[string]any)
	pool := dev["ipv4PoolRef"].(map[string]any)
	if dev["name"] != "net1" || dev["vlan"] != int64(50) || pool["kind"] != "GlobalInClusterIPPool" || pool["name"] != "caas-storage" {
		t.Errorf("storage NIC = %v", dev)
	}
	if vlan, _, _ := unstructured.NestedInt64(pmt.Object, "spec", "template", "spec", "network", "default", "vlan"); vlan != 30 {
		t.Errorf("net0 VLAN = %d, want the cluster's 30", vlan)
	}

	files, _, _ := unstructured.NestedSlice(kct.Object, "spec", "template", "spec", "files")
	var initiator string
	for _, f := range files {
		if f.(map[string]any)["path"] == "/etc/iscsi/initiatorname.iscsi" {
			initiator = f.(map[string]any)["content"].(string)
		}
	}
	if initiator != "InitiatorName=iqn.2026-12.io.hbang.caas:demo:{{ ds.meta_data.local_hostname }}\n" {
		t.Errorf("initiator file = %q", initiator)
	}
	if cmds, _, _ := unstructured.NestedStringSlice(kct.Object, "spec", "template", "spec", "preKubeadmCommands"); len(cmds) != 1 || !strings.Contains(cmds[0], "iscsid") {
		t.Errorf("preKubeadmCommands = %v, want iscsid restarted", cmds)
	}
}

// The hash must follow the spec: same spec, same name (or every reconcile would roll the
// workers); changed spec, new name (or CAPMOX rejects the update as immutable).
func TestWorkersStorageNetworkHashFollowsSpec(t *testing.T) {
	net := caasv1alpha1.TenantClusterNetworkSpec{VLAN: 30}
	name := func(tc *caasv1alpha1.TenantCluster, kind string) string {
		for _, o := range Workers(tc, net, testStorage) {
			if o.GetKind() == kind {
				return o.GetName()
			}
		}
		return ""
	}
	a, b := storageTenant(true), storageTenant(true)
	if name(a, "ProxmoxMachineTemplate") != name(b, "ProxmoxMachineTemplate") || name(a, "KubeadmConfigTemplate") != name(b, "KubeadmConfigTemplate") {
		t.Error("equal specs got different template names")
	}
	b.Spec.Workers[0].Cores = 8
	if name(a, "ProxmoxMachineTemplate") == name(b, "ProxmoxMachineTemplate") {
		t.Error("changing cores kept the ProxmoxMachineTemplate name")
	}
	b.Spec.SSHAuthorizedKeys = []string{"ssh-ed25519 AAAA test"}
	if name(a, "KubeadmConfigTemplate") == name(b, "KubeadmConfigTemplate") {
		t.Error("changing SSH keys kept the KubeadmConfigTemplate name")
	}
}
