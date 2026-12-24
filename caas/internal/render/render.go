/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

// Package render turns a TenantCluster + its TenantClusterNetwork into the Cluster
// API object bundle (Kamaji control plane, Proxmox infra, workers). Objects are
// emitted as unstructured so we don't need to vendor the CAPI/capmox/Kamaji Go
// types. Every object carries the fixes validated against the live homelab:
//   - KamajiControlPlane referenced as controlplane.cluster.x-k8s.io/v1alpha1
//   - worker NICs tagged with the cluster VLAN
//   - kubelet feature gates required by k8s 1.34
package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

// ProxmoxConfig holds the operator-level Proxmox API credentials shared by all
// tenants (rendered into a per-namespace Secret capmox reads).
type ProxmoxConfig struct {
	URL     string
	TokenID string // e.g. root@pam!CAPI
	Secret  string // the token secret value
}

const (
	// CAPI's own kinds are applied as v1beta2 (v1beta1 is deprecated and goes away in CAPI v1.16).
	// Their refs to other objects name only the API group (groupOf); CAPI resolves the version
	// from the referenced CRD's contract label.
	gvCore      = "cluster.x-k8s.io/v1beta2"
	gvBootstrap = "bootstrap.cluster.x-k8s.io/v1beta2"
	gvInfra     = "infrastructure.cluster.x-k8s.io/v1alpha1"
	gvKamaji    = "controlplane.cluster.x-k8s.io/v1alpha1"
	gvAddonHelm = "addons.cluster.x-k8s.io/v1alpha1" // CAAPH
	gvAddonCRS  = "addons.cluster.x-k8s.io/v1beta2"  // CAPI ClusterResourceSet

	credsSuffix         = "-proxmox-credentials"
	kubeletFeatureGates = "KubeletCrashLoopBackOffMax=true,KubeletEnsureSecretPulledImages=true"
	providerIDFromMeta  = "proxmox://{{ ds.meta_data.instance_id }}"
	kubeadmConfigSuffix = "-worker"

	// Cilium chart installed into every tenant by CAAPH. Bumping the version here upgrades
	// all tenants (reconcileStrategy Continuous).
	ciliumRepo    = "https://helm.cilium.io"
	ciliumVersion = "1.19.1"

	// Metrics stack, installed in every tenant (the API server reaches metrics-server through
	// the Konnectivity tunnel). Bump a version here to upgrade every tenant.
	csrApproverRepo      = "https://postfinance.github.io/kubelet-csr-approver"
	csrApproverVersion   = "1.2.15"
	metricsServerRepo    = "https://kubernetes-sigs.github.io/metrics-server/"
	metricsServerVersion = "3.14.0"

	// kubeadm applies files named <target>+<patchtype>.yaml from this directory on join.
	kubeadmPatchDir     = "/etc/kubeadm/patches"
	kubeletServingPatch = kubeadmPatchDir + "/kubeletconfiguration+merge.yaml"
)

// StorageNetwork is the operator's storage VLAN. Workers of tenants with spec.storageNetwork get
// a second NIC (net1) on it, addressed from IPPool, a GlobalInClusterIPPool shared by all
// tenants. The VLAN has no router: the pool's gateway is a placeholder CAPMOX requires, and its
// default route carries a high metric (set on the pool) so net0's route always wins.
type StorageNetwork struct {
	VLAN   int
	IPPool string
}

// Enabled reports whether the operator has a storage network to offer.
func (s StorageNetwork) Enabled() bool { return s.VLAN != 0 && s.IPPool != "" }

// IQNPrefix starts the iSCSI initiator name of every worker on a storage network; the name
// continues with :<cluster>:<hostname>.
const IQNPrefix = "iqn.2026-12.io.hbang.caas"

// iscsiInitiatorFile is where open-iscsi reads the node's initiator name.
const iscsiInitiatorFile = "/etc/iscsi/initiatorname.iscsi"

// KonnectivityPort is where the tenant's Konnectivity agents dial the control plane.
const KonnectivityPort = 8132

// GVKs the controller reads/deletes outside of rendering.
const (
	HelmChartProxyAPIVersion   = gvAddonHelm
	HelmReleaseProxyAPIVersion = gvAddonHelm
	// HelmChartProxyNameLabel is set by CAAPH on each HelmReleaseProxy it creates.
	HelmChartProxyNameLabel = "helmreleaseproxy.addons.cluster.x-k8s.io/helmchartproxy-name"
)

// NamespacePrefix starts the name of every new cluster's management namespace, so a cluster
// name can't collide with a namespace that already exists on the management cluster (e.g. a
// cluster named "monitoring").
const NamespacePrefix = "cluster-"

// ClusterNamespace is the dedicated namespace the operator creates for a cluster's
// CAPI bundle, credentials and kubeconfig: the one recorded in status.namespace, or
// "cluster-<name>" for a new cluster. Clusters created before the prefix keep the
// namespace they have (named after the cluster; the controller re-adopts it by its ownership
// labels if status is lost). The TenantCluster object itself lives in the control namespace.
func ClusterNamespace(tc *caasv1alpha1.TenantCluster) string {
	if tc.Status.Namespace != "" {
		return tc.Status.Namespace
	}
	return NamespacePrefix + tc.Name
}

// CredentialsSecretName is the capmox credentials secret name for a cluster.
func CredentialsSecretName(tc *caasv1alpha1.TenantCluster) string {
	return tc.Name + credsSuffix
}

// KubeProxyReplaced reports whether Cilium replaces kube-proxy in this tenant. With no CNI
// nothing would route Services, so Kamaji's kube-proxy addon stays.
func KubeProxyReplaced(tc *caasv1alpha1.TenantCluster) bool {
	return tc.Spec.CNI.Type != "none"
}

// ExternalDNSHostnameAnnotation asks ExternalDNS for a DNS record for a Service. ExternalDNS
// 0.24+ ignores the older external-dns.alpha.kubernetes.io/ prefix.
const ExternalDNSHostnameAnnotation = "external-dns.kubernetes.io/hostname"

// APIServerHostname is the DNS name of a cluster's API server, api-<name>.<domain>, or "" when
// domain is empty. Cluster names are DNS labels of at most 55 characters, so it fits a label.
func APIServerHostname(tc *caasv1alpha1.TenantCluster, domain string) string {
	if domain == "" {
		return ""
	}
	return "api-" + tc.Name + "." + domain
}

// ControlPlane renders the KamajiControlPlane. It does not depend on the
// allocation, so it can be applied first to obtain the control-plane VIP.
//
// With a dnsDomain, the API server also gets the name api-<name>.<dnsDomain>: Kamaji adds it to
// the serving certificate (and reissues the certificate, from the same CA, for a running
// cluster), and the annotation on the control plane's LoadBalancer Service has ExternalDNS
// publish the record. controlPlaneEndpoint stays the IP, so nothing in the cluster depends on
// the name.
func ControlPlane(tc *caasv1alpha1.TenantCluster, dnsDomain string) *unstructured.Unstructured {
	addons := map[string]any{"coreDNS": map[string]any{}}
	if !KubeProxyReplaced(tc) {
		addons["kubeProxy"] = map[string]any{}
	}
	// Konnectivity, always: Kamaji adds the server sidecar + egress selector, exposes the port on
	// the control plane's LoadBalancer Service, and deploys the agent DaemonSet into the tenant.
	// Without it the API server, running on the management cluster, can't reach pod and Service
	// IPs in the tenant, so admission webhooks and aggregated APIs silently time out.
	addons["konnectivity"] = map[string]any{
		"server": map[string]any{"port": int64(KonnectivityPort)},
		"agent":  map[string]any{"mode": "DaemonSet"},
	}
	network := map[string]any{"serviceType": "LoadBalancer"}
	if host := APIServerHostname(tc, dnsDomain); host != "" {
		network["certSANs"] = []any{host}
		network["serviceAnnotations"] = map[string]any{ExternalDNSHostnameAnnotation: host}
	}
	return obj(gvKamaji, "KamajiControlPlane", tc.Name, ClusterNamespace(tc), map[string]any{
		"dataStoreName": "default",
		"addons":        addons,
		"kubelet": map[string]any{
			"cgroupfs":              "systemd",
			"preferredAddressTypes": []any{"InternalIP"},
		},
		"network":  network,
		"replicas": int64(tc.Spec.ControlPlane.Replicas),
		"version":  tc.Spec.KubernetesVersion,
	})
}

// CredentialsSecret renders the capmox credentials Secret for the cluster's namespace.
func CredentialsSecret(tc *caasv1alpha1.TenantCluster, cfg ProxmoxConfig) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("Secret")
	u.SetName(CredentialsSecretName(tc))
	u.SetNamespace(ClusterNamespace(tc))
	_ = unstructured.SetNestedStringMap(u.Object, map[string]string{
		"url":    cfg.URL,
		"token":  cfg.TokenID,
		"secret": cfg.Secret,
	}, "stringData")
	return u
}

// InfraCluster renders the ProxmoxCluster. endpoint must be the Kamaji VIP
// (host:port handled by caller via host/port fields).
func InfraCluster(tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec, host string, port int64) *unstructured.Unstructured {
	dns := net.DNS
	if len(dns) == 0 {
		dns = []string{"8.8.8.8", "1.1.1.1"}
	}
	prefix := 24
	if p, err := netip.ParsePrefix(net.NodeSubnet); err == nil {
		prefix = p.Bits()
	}
	// NOTE: allowedNodes is deliberately NOT set. Our image templates are on
	// node-local storage (local-lvm), so a VM can only be cloned onto the node that
	// holds its template. Per the capmox CRD: "If neither a Target nor AllowedNodes
	// was set, the VM will be cloned onto the same node as SourceNode." That pins
	// each worker pool to its template's node and avoids the illegal cross-node
	// clone ("500 can't clone VM to node X (VM uses local storage)") that otherwise
	// left VMs stranded. (target= is not an option — it requires shared storage.)
	return obj(gvInfra, "ProxmoxCluster", tc.Name, ClusterNamespace(tc), map[string]any{
		"dnsServers":                  toAnySlice(dns),
		"externalManagedControlPlane": true,
		"controlPlaneEndpoint": map[string]any{
			"host": host,
			"port": port,
		},
		"ipv4Config": map[string]any{
			"addresses": []any{net.HostRange.Start + "-" + net.HostRange.End},
			"gateway":   net.Gateway,
			"prefix":    int64(prefix),
		},
		"credentialsRef": map[string]any{
			"name":      CredentialsSecretName(tc),
			"namespace": ClusterNamespace(tc),
		},
	})
}

// Cluster renders the top-level CAPI Cluster wiring Kamaji + Proxmox together.
func Cluster(tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec) *unstructured.Unstructured {
	// v1beta2, whose refs name only the API group: CAPI resolves the version from the provider's
	// CRD. Applied as v1beta1, the Cluster's generation went up on every apply (every 30s) without
	// any stored change: the API server compares old and new in the applied version, and the stored
	// Cluster converts back to v1beta1 with the refs' namespace and CAPMOX's contract version
	// (v1alpha2) filled in, which never matched what was sent.
	u := obj(gvCore, "Cluster", tc.Name, ClusterNamespace(tc), map[string]any{
		"clusterNetwork": map[string]any{
			"pods":     map[string]any{"cidrBlocks": []any{net.Pods}},
			"services": map[string]any{"cidrBlocks": []any{net.Services}},
		},
		"controlPlaneRef": map[string]any{
			"apiGroup": groupOf(gvKamaji),
			"kind":     "KamajiControlPlane",
			"name":     tc.Name,
		},
		"infrastructureRef": map[string]any{
			"apiGroup": groupOf(gvInfra),
			"kind":     "ProxmoxCluster",
			"name":     tc.Name,
		},
	})
	// Never copy ArgoCD's tracking label: ArgoCD would then prune the Cluster as part of the TenantCluster's app.
	labels := map[string]string{caasv1alpha1.LabelCluster: tc.Name}
	for k, v := range tc.Labels {
		if k != "app.kubernetes.io/instance" && !strings.HasPrefix(k, "argocd.argoproj.io/") &&
			!strings.HasPrefix(k, "caas.hbang.io/") {
			labels[k] = v
		}
	}
	u.SetLabels(labels)
	return u
}

// CNIName is the name of the cluster's CNI HelmChartProxy.
func CNIName(tc *caasv1alpha1.TenantCluster) string {
	return tc.Name + "-cilium"
}

// CNI renders a CAAPH HelmChartProxy installing Cilium into this one cluster (selected by
// caas.hbang.io/cluster). Values are baked in here rather than via valuesTemplate since the
// operator already knows them. takeOwnership lets Helm adopt the Cilium objects on tenants
// that predate CAAPH (applied from a pre-rendered manifest). wait is off: Cilium pods can't
// go Ready until workers join, and nodes can't join Ready without Cilium.
//
// Cilium replaces kube-proxy, so it can't reach the API server through the kubernetes
// Service ClusterIP and is pointed at the Kamaji endpoint (apiHost:apiPort) directly. L2
// announcements answer ARP for LoadBalancer IPs on the node VLAN; they require kube-proxy
// replacement.
func CNI(tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec, apiHost string, apiPort int64) *unstructured.Unstructured {
	return helmChartProxy(tc, CNIName(tc), ciliumRepo, "cilium", ciliumVersion, "cilium", fmt.Sprintf(`ipam:
  mode: cluster-pool
  operator:
    clusterPoolIPv4PodCIDRList: [%q]
operator:
  replicas: 1
kubeProxyReplacement: true
k8sServiceHost: %q
k8sServicePort: %d
l2announcements:
  enabled: true
`, net.Pods, apiHost, apiPort))
}

// helmChartProxy renders a CAAPH HelmChartProxy installing chart into this one cluster
// (selected by caas.hbang.io/cluster), kept in sync (Continuous). takeOwnership lets Helm
// adopt objects created before CAAPH managed them.
func helmChartProxy(tc *caasv1alpha1.TenantCluster, name, repo, chart, version, release, values string) *unstructured.Unstructured {
	return obj(gvAddonHelm, "HelmChartProxy", name, ClusterNamespace(tc), map[string]any{
		"clusterSelector": map[string]any{
			"matchLabels": map[string]any{caasv1alpha1.LabelCluster: tc.Name},
		},
		"repoURL":           repo,
		"chartName":         chart,
		"version":           version,
		"releaseName":       release,
		"namespace":         "kube-system",
		"reconcileStrategy": "Continuous",
		"options":           map[string]any{"takeOwnership": true},
		"valuesTemplate":    values,
	})
}

// MetricsServerName is the HelmChartProxy installing metrics-server.
func MetricsServerName(tc *caasv1alpha1.TenantCluster) string { return tc.Name + "-metrics-server" }

// MetricsAddons renders what kubectl top needs with full TLS verification: kubelet-csr-approver
// (approves the kubelets' serving-certificate requests, see kubeadmConfigTemplate) and
// metrics-server with its secure defaults. The approver only approves nodes named
// <cluster>-worker-* whose IPs are inside the node subnet. The API server reaches
// metrics-server (an aggregated API) through Konnectivity.
func MetricsAddons(tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec) []*unstructured.Unstructured {
	approver := helmChartProxy(tc, tc.Name+"-kubelet-csr-approver", csrApproverRepo, "kubelet-csr-approver",
		csrApproverVersion, "kubelet-csr-approver", fmt.Sprintf(`providerRegex: ^%s-worker-.+$
providerIpPrefixes:
- %q
bypassDnsResolution: true
replicas: 1
`, regexp.QuoteMeta(tc.Name), net.NodeSubnet))
	metrics := helmChartProxy(tc, MetricsServerName(tc), metricsServerRepo, "metrics-server",
		metricsServerVersion, "metrics-server", "")
	return []*unstructured.Unstructured{approver, metrics}
}

// BaseName names the ClusterResourceSet and ConfigMap carrying objects every tenant needs.
func BaseName(tc *caasv1alpha1.TenantCluster) string {
	return tc.Name + "-base"
}

// baseManifest grants the API server's kubelet client (Kamaji's
// kube-apiserver-kubelet-client cert) the kubelet API. Without it the kubelet's webhook
// authorizer rejects nodes/proxy, so kubectl logs/exec/port-forward fail.
const baseManifest = `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: caas:apiserver-kubelet-client
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: system:kubelet-api-admin
subjects:
- apiGroup: rbac.authorization.k8s.io
  kind: User
  name: kube-apiserver-kubelet-client
`

// Base renders a ConfigMap with baseManifest plus a ClusterResourceSet (Reconcile strategy)
// applying it to this one cluster. CAPI applies it once the control plane is reachable.
func Base(tc *caasv1alpha1.TenantCluster) []*unstructured.Unstructured {
	return resourceSet(tc, BaseName(tc), "base.yaml", baseManifest)
}

// resourceSet renders a ConfigMap holding manifest under key and a ClusterResourceSet that
// applies it to this cluster only (selected by caas.hbang.io/cluster).
func resourceSet(tc *caasv1alpha1.TenantCluster, name, key, manifest string) []*unstructured.Unstructured {
	cm := &unstructured.Unstructured{}
	cm.SetAPIVersion("v1")
	cm.SetKind("ConfigMap")
	cm.SetName(name)
	cm.SetNamespace(ClusterNamespace(tc))
	_ = unstructured.SetNestedStringMap(cm.Object, map[string]string{key: manifest}, "data")

	crs := obj(gvAddonCRS, "ClusterResourceSet", name, ClusterNamespace(tc), map[string]any{
		"clusterSelector": map[string]any{
			"matchLabels": map[string]any{caasv1alpha1.LabelCluster: tc.Name},
		},
		"resources": []any{map[string]any{"kind": "ConfigMap", "name": name}},
		"strategy":  "Reconcile",
	})
	return []*unstructured.Unstructured{cm, crs}
}

// LoadBalancerName names the ClusterResourceSet and ConfigMap carrying the tenant's LB config.
func LoadBalancerName(tc *caasv1alpha1.TenantCluster) string {
	return tc.Name + "-cilium-lb"
}

// LoadBalancer renders a ConfigMap holding a CiliumLoadBalancerIPPool (the network's
// loadBalancerRange) and a CiliumL2AnnouncementPolicy (announce every LB IP from every
// node), plus a ClusterResourceSet that applies it to this one cluster. The Reconcile
// strategy re-applies when the ConfigMap changes. Returns nil when the network has no LB
// range or Cilium isn't installed.
func LoadBalancer(tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec) []*unstructured.Unstructured {
	lb := net.LoadBalancerRange
	if lb == nil || !KubeProxyReplaced(tc) {
		return nil
	}
	manifest := fmt.Sprintf(`apiVersion: cilium.io/v2
kind: CiliumLoadBalancerIPPool
metadata:
  name: caas-default
spec:
  blocks:
  - start: %q
    stop: %q
---
apiVersion: cilium.io/v2alpha1
kind: CiliumL2AnnouncementPolicy
metadata:
  name: caas-default
spec:
  loadBalancerIPs: true
`, lb.Start, lb.End)
	return resourceSet(tc, LoadBalancerName(tc), "cilium-lb.yaml", manifest)
}

// Workers renders the shared KubeadmConfigTemplate plus, per pool, a
// ProxmoxMachineTemplate and a MachineDeployment. All pools share one KubeadmConfigTemplate.
//
// With a storage network (spec.storageNetwork and an operator StorageNetwork), both templates
// are named after a hash of their spec. CAPMOX makes a ProxmoxMachineTemplate immutable, so a
// changed spec needs a new name, and the MachineDeployment pointing at the new name is what
// rolls the workers. Without one the names stay fixed, so tenants that don't use it render
// exactly as before.
func Workers(tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec, storage StorageNetwork) []*unstructured.Unstructured {
	withStorage := tc.Spec.StorageNetwork && storage.Enabled()
	kct := kubeadmConfigTemplate(tc, withStorage)
	if withStorage {
		kct.SetName(kct.GetName() + "-" + specHash(kct))
	}
	out := []*unstructured.Unstructured{kct}
	for _, p := range tc.Spec.Workers {
		network := map[string]any{
			"default": map[string]any{
				"bridge": "vmbr0",
				"model":  "virtio",
				"vlan":   int64(net.VLAN), // VLAN tag — without it the VM has no L2 path
			},
		}
		if withStorage {
			network["additionalDevices"] = []any{map[string]any{
				"name":   "net1",
				"bridge": "vmbr0",
				"model":  "virtio",
				"vlan":   int64(storage.VLAN),
				"ipv4PoolRef": map[string]any{
					"apiGroup": "ipam.cluster.x-k8s.io",
					"kind":     "GlobalInClusterIPPool",
					"name":     storage.IPPool,
				},
			}}
		}
		pmt := obj(gvInfra, "ProxmoxMachineTemplate", poolName(tc, p), ClusterNamespace(tc), map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"disks": map[string]any{
						"bootVolume": map[string]any{"disk": "scsi0", "sizeGb": int64(p.DiskGiB)},
					},
					"format":     "raw",
					"full":       true,
					"memoryMiB":  int64(p.MemoryMiB),
					"network":    network,
					"numCores":   int64(p.Cores),
					"numSockets": int64(1),
					"sourceNode": p.SourceNode,
					"templateID": int64(p.TemplateID),
				},
			},
		})
		if withStorage {
			pmt.SetName(pmt.GetName() + "-" + specHash(pmt))
		}
		out = append(out,
			pmt,
			obj(gvCore, "MachineDeployment", poolName(tc, p), ClusterNamespace(tc), map[string]any{
				"clusterName": tc.Name,
				"replicas":    int64(p.Replicas),
				"selector":    map[string]any{"matchLabels": nil},
				"template": map[string]any{
					"metadata": map[string]any{
						"labels": map[string]any{"node-role.kubernetes.io/node": ""},
					},
					"spec": map[string]any{
						"clusterName": tc.Name,
						"version":     tc.Spec.KubernetesVersion,
						"bootstrap": map[string]any{
							"configRef": map[string]any{
								"apiGroup": groupOf(gvBootstrap),
								"kind":     "KubeadmConfigTemplate",
								"name":     kct.GetName(),
							},
						},
						"infrastructureRef": map[string]any{
							"apiGroup": groupOf(gvInfra),
							"kind":     "ProxmoxMachineTemplate",
							"name":     pmt.GetName(),
						},
					},
				},
			}))
	}
	return out
}

func kubeadmConfigTemplate(tc *caasv1alpha1.TenantCluster, withStorage bool) *unstructured.Unstructured {
	keys := toAnySlice(tc.Spec.SSHAuthorizedKeys)
	// v1beta2 rejects an empty users list (minItems 1), so leave it out when there are no keys.
	var users []any
	if len(keys) > 0 {
		users = append(users, map[string]any{"name": "root", "sshAuthorizedKeys": keys})
	}
	join := map[string]any{
		"nodeRegistration": map[string]any{
			// v1beta2: a list of name/value pairs (v1beta1 had a map); CAPI keeps it sorted by name.
			"kubeletExtraArgs": []any{
				map[string]any{"name": "feature-gates", "value": kubeletFeatureGates}, // required on k8s 1.34
				map[string]any{"name": "provider-id", "value": providerIDFromMeta},
			},
		},
	}
	spec := map[string]any{"joinConfiguration": join}
	if users != nil {
		spec["users"] = users
	}
	// The kubelet requests a serving certificate (with its IPs) from the cluster CA instead of
	// self-signing one; kubelet-csr-approver approves it (MetricsAddons). Only takes effect on
	// nodes created after this is set.
	join["patches"] = map[string]any{"directory": kubeadmPatchDir}
	files := []any{map[string]any{
		"path":        kubeletServingPatch,
		"owner":       "root:root",
		"permissions": "0644",
		"content":     "serverTLSBootstrap: true\n",
	}}
	if withStorage {
		// The worker image carries one initiator name for every VM cloned from it, and a NAS
		// can't tell such nodes apart. Name each node after its cluster and hostname instead
		// (cloud-init fills in the hostname); restart iscsid in case it already read the old one.
		files = append(files, map[string]any{
			"path":        iscsiInitiatorFile,
			"owner":       "root:root",
			"permissions": "0644",
			"content":     "InitiatorName=" + IQNPrefix + ":" + tc.Name + ":{{ ds.meta_data.local_hostname }}\n",
		})
		spec["preKubeadmCommands"] = []any{"systemctl try-restart iscsid.service"}
	}
	spec["files"] = files
	return obj(gvBootstrap, "KubeadmConfigTemplate", tc.Name+kubeadmConfigSuffix, ClusterNamespace(tc), map[string]any{
		"template": map[string]any{"spec": spec},
	})
}

// --- helpers ---

func poolName(tc *caasv1alpha1.TenantCluster, p caasv1alpha1.WorkerPool) string {
	return fmt.Sprintf("%s-worker-%s", tc.Name, p.Name)
}

func toAnySlice(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// specHash is a short hash of o's spec, for naming templates after their content.
// encoding/json sorts map keys, so equal specs hash equally.
func specHash(o *unstructured.Unstructured) string {
	b, err := json.Marshal(o.Object["spec"])
	if err != nil {
		panic(fmt.Sprintf("marshal %s spec: %v", o.GetKind(), err)) // only plain maps, slices and scalars
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:8]
}

// groupOf returns the API group of a group/version string.
func groupOf(gv string) string {
	g, _, _ := strings.Cut(gv, "/")
	return g
}

func obj(apiVersion, kind, name, namespace string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetName(name)
	u.SetNamespace(namespace)
	u.Object["spec"] = spec
	return u
}
