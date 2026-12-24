/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Condition types set on a TenantCluster.
const (
	ConditionVLANAllocated     = "VLANAllocated"
	ConditionNetworkReady      = "NetworkReady"
	ConditionControlPlaneReady = "ControlPlaneReady"
	ConditionWorkersReady      = "WorkersReady"
	ConditionCNIReady          = "CNIReady"
	// ConditionLoadBalancerReady: the Cilium LB IP pool + L2 policy were applied to the
	// tenant. Informational; it does not gate Ready.
	ConditionLoadBalancerReady = "LoadBalancerReady"
	// ConditionMetricsReady: metrics-server (and the kubelet serving-cert approver) is installed,
	// so kubectl top works. Informational; it does not gate Ready.
	ConditionMetricsReady = "MetricsReady"
	// ConditionEdgeReady: every HTTPRoute the tenant attached to the caas edge Gateway is
	// published on the management cluster's edge Gateway. Only set with spec.ingress;
	// informational, does not gate Ready.
	ConditionEdgeReady = "EdgeReady"
	ConditionReady     = "Ready"
)

// Phases for TenantCluster.status.phase.
const (
	PhasePending      = "Pending"
	PhaseAllocating   = "Allocating"
	PhaseProvisioning = "Provisioning"
	PhaseReady        = "Ready"
	PhaseDeleting     = "Deleting"
	PhaseFailed       = "Failed"
)

// PoolRef is deprecated and ignored; kept so existing manifests still validate.
type PoolRef struct {
	// +optional
	Name string `json:"name,omitempty"`
}

// NetworkPin pins the VLAN and/or node subnet instead of allocating them. Only read when
// the network is first generated.
type NetworkPin struct {
	// +kubebuilder:validation:Minimum=2
	// +kubebuilder:validation:Maximum=4009
	// +optional
	VLAN int `json:"vlan,omitempty"`
	// +optional
	NodeSubnet string `json:"nodeSubnet,omitempty"`
}

// ControlPlaneSpec configures the Kamaji hosted control plane. Every control plane gets Kamaji's
// Konnectivity addon: an agent in the tenant tunnels out to it (tcp/8132) so the API server can
// reach pod and Service IPs (admission webhooks, aggregated APIs such as metrics-server,
// service proxy), which it otherwise can't from the management cluster.
type ControlPlaneSpec struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=3
	Replicas int32 `json:"replicas"`
}

// CNISpec selects the CNI installed into the tenant cluster (Phase 2).
type CNISpec struct {
	// +kubebuilder:validation:Enum=none;cilium
	// +kubebuilder:default=cilium
	Type string `json:"type,omitempty"`
}

// WorkerPool is one MachineDeployment's worth of Proxmox worker VMs, pinned to a
// Proxmox source node and image template.
type WorkerPool struct {
	// Name is the pool name; used to name the MachineDeployment and templates.
	Name string `json:"name"`
	// SourceNode is the Proxmox node the template lives on / VMs are cloned to.
	SourceNode string `json:"sourceNode"`
	// TemplateID is the Proxmox VMID of the pre-baked image template.
	TemplateID int `json:"templateID"`
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=1
	Replicas int32 `json:"replicas"`
	// +kubebuilder:default=4
	Cores int `json:"cores"`
	// +kubebuilder:default=16384
	MemoryMiB int `json:"memoryMiB"`
	// +kubebuilder:default=100
	DiskGiB int `json:"diskGiB"`
}

// TenantClusterSpec is the user's intent for a cluster.
type TenantClusterSpec struct {
	// +kubebuilder:default="v1.34.3"
	KubernetesVersion string `json:"kubernetesVersion"`
	// +optional
	PoolRef PoolRef `json:"poolRef,omitempty"`
	// +optional
	Network *NetworkPin `json:"network,omitempty"`
	// +optional
	ControlPlane ControlPlaneSpec `json:"controlPlane,omitempty"`
	// +optional
	CNI CNISpec `json:"cni,omitempty"`
	// +kubebuilder:validation:MinItems=1
	Workers []WorkerPool `json:"workers"`
	// +optional
	SSHAuthorizedKeys []string `json:"sshAuthorizedKeys,omitempty"`
	// Ingress publishes the tenant's HTTP apps through the management cluster's edge
	// Gateway. Unset means the tenant publishes nothing and caas never connects to it.
	// +optional
	Ingress *IngressSpec `json:"ingress,omitempty"`
	// StorageNetwork gives every worker a second NIC on the operator's storage VLAN, so iSCSI
	// or NFS to a NAS on that VLAN goes through the switch instead of the gateway, and an iSCSI
	// initiator name of its own, iqn.2026-12.io.hbang.caas:<cluster>:<hostname>, so a NAS can
	// allow the cluster's nodes by pattern (…:<cluster>:*). Turning it on or off replaces the
	// workers. Has no effect when the operator has no storage network configured.
	// +optional
	StorageNetwork bool `json:"storageNetwork,omitempty"`
}

// IngressSpec lists what a tenant may publish on the edge. Inside the tenant, apps attach
// HTTPRoutes to the Gateway caas-edge/edge; caas copies the granted ones to the management
// cluster and keeps their backends pointed at the Services' live LoadBalancer IPs.
type IngressSpec struct {
	// Hostnames the tenant may publish: exact names (app.example.com) or names with one
	// leading wildcard label (*.example.com, which matches any name ending in .example.com).
	// A hostname granted to two tenants goes to the older one.
	// +kubebuilder:validation:MaxItems=64
	// +listType=set
	// +optional
	Hostnames []Hostname `json:"hostnames,omitempty"`
}

// Hostname is a DNS name, optionally starting with a "*." wildcard label (same rules as the
// Gateway API Hostname type).
// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=253
// +kubebuilder:validation:Pattern=`^(\*\.)?[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
type Hostname string

// Allocation mirrors the TenantClusterNetwork spec for display.
type Allocation struct {
	// +optional
	VLAN int `json:"vlan,omitempty"`
	// +optional
	NodeSubnet string `json:"nodeSubnet,omitempty"`
	// +optional
	Gateway string `json:"gateway,omitempty"`
	// +optional
	HostRange string `json:"hostRange,omitempty"`
	// +optional
	LoadBalancerRange string `json:"loadBalancerRange,omitempty"`
	// +optional
	PodCIDR string `json:"podCIDR,omitempty"`
	// +optional
	ServiceCIDR string `json:"serviceCIDR,omitempty"`
}

// EdgeStatus is the edge's view of one tenant.
type EdgeStatus struct {
	// Routes are the tenant HTTPRoutes attached to the caas edge Gateway.
	// +optional
	Routes []EdgeRoute `json:"routes,omitempty"`
}

// EdgeRoute is one tenant HTTPRoute and what became of it on the edge.
type EdgeRoute struct {
	// Namespace and Name identify the HTTPRoute inside the tenant.
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Hostnames are the route's hostnames that were granted and published.
	// +optional
	Hostnames []string `json:"hostnames,omitempty"`
	// Published is true when the route is on the edge Gateway with at least one backend.
	Published bool `json:"published"`
	// Message explains what is missing when the route isn't published, or what was ignored.
	// +optional
	Message string `json:"message,omitempty"`
}

// ObservedWorkers summarises worker MachineDeployment rollout.
type ObservedWorkers struct {
	Desired int32 `json:"desired"`
	Ready   int32 `json:"ready"`
}

// LabelCluster / LabelControlNamespace mark an operator-created per-cluster
// namespace with the name and control namespace of the owning TenantCluster (kept
// as two labels because a label value may not contain '/'). The controller only
// adopts/deletes namespaces whose labels match, so it never touches pre-existing
// or unrelated namespaces.
const (
	LabelCluster          = "caas.hbang.io/cluster"
	LabelControlNamespace = "caas.hbang.io/control-namespace"
)

// LabelManagedBy records what created a TenantCluster so the web UI only mutates
// (scale/delete) clusters it owns. The UI stamps ManagedByUI on create; anything
// without it (GitOps-applied, kubectl-applied, …) is read-only in the UI and must
// be changed through its own source of truth.
const LabelManagedBy = "caas.hbang.io/managed-by"

// ManagedByUI is the LabelManagedBy value stamped on UI-created clusters.
const ManagedByUI = "ui"

// TenantClusterStatus is the observed state of a TenantCluster.
type TenantClusterStatus struct {
	// +optional
	Phase string `json:"phase,omitempty"`
	// Namespace is the dedicated namespace the operator created for this cluster's
	// CAPI bundle, credentials and kubeconfig.
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// +optional
	NetworkRef string `json:"networkRef,omitempty"`
	// +optional
	Allocation Allocation `json:"allocation,omitzero"`
	// +optional
	ControlPlaneEndpoint string `json:"controlPlaneEndpoint,omitempty"`
	// +optional
	KubeconfigSecretRef string `json:"kubeconfigSecretRef,omitempty"`
	// +optional
	ObservedWorkers ObservedWorkers `json:"observedWorkers,omitzero"`
	// Edge reports what the edge publishes for this tenant. Only set with spec.ingress.
	// +optional
	Edge *EdgeStatus `json:"edge,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=tc
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="VLAN",type=integer,JSONPath=`.status.allocation.vlan`
// +kubebuilder:printcolumn:name="Endpoint",type=string,JSONPath=`.status.controlPlaneEndpoint`
// +kubebuilder:printcolumn:name="Workers",type=string,JSONPath=`.status.observedWorkers.ready`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 55",message="name must be at most 55 characters: the cluster's management namespace is cluster-<name>"

// TenantCluster is the Schema for the tenantclusters API.
type TenantCluster struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec TenantClusterSpec `json:"spec"`
	// +optional
	Status TenantClusterStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// TenantClusterList contains a list of TenantCluster.
type TenantClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []TenantCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&TenantCluster{}, &TenantClusterList{})
}
