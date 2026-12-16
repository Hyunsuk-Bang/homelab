# internal/controller

Three reconcilers. Helpers called from one place are inlined into `Reconcile`, so each
reconciler reads top to bottom in the order below.

## TenantCluster (`tenantcluster_controller.go`, `tenantcluster_network.go`)
Orchestrates the lifecycle. `MaxConcurrentReconciles=1` (serializes allocation). Status is
written once per reconcile via a deferred non-optimistic merge patch (avoids resourceVersion
conflicts). Also watches `TenantClusterNetwork`s, mapped back by `spec.clusterRef`.

Reconcile order (create):
1. `ensureNetwork` — get or generate (once) the cluster-scoped `TenantClusterNetwork` named
   after the cluster: legacy clusters keep their `status.allocation` addressing
   (`allocator.FromLegacy`), others are allocated from `Network` (`allocator.Config`) honouring
   `spec.network` pins. Existing networks are listed via the uncached `APIReader`. Refuses a
   same-named network owned by another cluster. Mirrors the spec into `status.allocation`.
2. `adoptLegacyNamespace`, then the per-cluster namespace `cluster-<name>` (or the
   recorded `status.namespace`; a pre-prefix namespace named after the cluster is re-adopted by
   its ownership labels if status is lost), dual ownership labels (never adopts a ns it
   doesn't own)
3. copy the network's `Ready` condition to `NetworkReady`
4. apply KamajiControlPlane **+ Cluster + creds together**, then wait for the Kamaji
   endpoint, then (only once `NetworkReady`) apply ProxmoxCluster + workers — `internal/render`,
   fed the network spec
5. mirror CP/worker status; apply the Cilium **HelmChartProxy** (CAAPH, the
   Cluster API Helm addon provider, must be installed on mgmt) and sets `CNIReady` from the
   `Ready` condition of the HelmReleaseProxy CAAPH creates for it (found by the
   `helmreleaseproxy.addons.cluster.x-k8s.io/helmchartproxy-name` label). Re-checked every
   reconcile. Cilium gets the endpoint (`host`/`port`) because it replaces kube-proxy.
   Then (only once `CNIReady`, so Cilium's CRDs exist) applies the LB
   ConfigMap + ClusterResourceSet and mirrors the CRS `ResourcesApplied` condition into
   `LoadBalancerReady` — informational, it does **not** gate `Ready`.
6. `Ready = Network && ControlPlane && Workers && CNI`

Delete (finalizer-gated, ordered): orphan CAAPH proxies (delete + strip
finalizers, no Helm uninstall — CAAPH retries a failed uninstall forever while the Cluster
exists, which would wedge the namespace) → delete CAPI Cluster (VMs torn down
while creds Secret still exists) → delete namespace (only if owned; a namespace it doesn't own
is neither deleted nor waited for) → delete the `TenantClusterNetwork` and
wait until it is gone (its finalizer removes the UniFi network) → release finalizer.

## TenantClusterNetwork (`tenantclusternetwork_controller.go`)
The only component that talks to the network controller (`network.Provider`). Adds the
`caas.hbang.io/network` finalizer, validates the spec (`allocator.ValidateSpec` → `InvalidSpec`),
checks cross-object uniqueness (same VLAN / overlapping subnet with an **older** network →
`Conflict=True`, never provisioned, and its deletion never calls `DeleteNetwork`), then
`EnsureNetwork` → `Ready`, `status.resourceRefs`. Resyncs every 5 min to repair drift. On delete:
`DeleteNetwork`, then release the finalizer (failures keep it, phase `Deleting`).

## Edge (`edge_controller.go`, logic in `internal/edge`)
Only registered with `--edge-gateway`. Reconciles TenantClusters with `spec.ingress` (separate
controller, `Named("edge")`); writes only `EdgeReady` + `status.edge`, with an optimistic-lock
merge patch so it never overwrites the TenantCluster reconciler's status. Per reconcile: kubeconfig
Secret → `edge.Registry` connection → reachability check (unreachable: mark the tenant's published
endpoints not ready, retry in 30 s) → install tenant prerequisites (Gateway API CRDs if missing,
`caas-edge` GatewayClass/Gateway) → add tenant watches once per connection (HTTPRoute on generation
change, Services and EndpointSlices on every change) → `ResolveGrants` across all TenantClusters →
`edge.Build` → label the management namespace `caas.hbang.io/edge=true`, server-side-apply the
plan, prune stale objects by label → write route/Gateway/GatewayClass status in the tenant. Resyncs
every 5 min. Dropping `spec.ingress` (or deletion) prunes the management objects and closes the
connection. Also watches its own management objects (repairs edits) and kubeconfig Secrets.

Tests: `tenantclusternetwork_controller_unit_test.go` (fake client + fake provider) and the
envtest suite (`tenantcluster_controller_test.go`, real CRDs/CEL).

Why no ownerRefs on the bundle: it lives in the per-cluster namespace while the
TenantCluster lives in the control namespace — ownerRefs can't cross namespaces, so cleanup
is by deleting the namespace. RBAC markers here drive `make manifests`.

Critical invariants the renderer must keep (see `internal/render`): KamajiControlPlane ref =
`v1alpha1`; worker NIC VLAN-tagged; kubelet feature gates for k8s 1.34.
