# internal/render

Renders the Cluster API bundle for a `TenantCluster` + its `TenantClusterNetworkSpec` (VLAN,
host range, gateway, prefix, DNS, pod/service CIDRs) as **unstructured** objects (so we don't
vendor CAPI/capmox/Kamaji Go types). The controller server-side-applies what these return.

Objects: credentials Secret, KamajiControlPlane, Cluster, ProxmoxCluster, per worker pool
a KubeadmConfigTemplate / ProxmoxMachineTemplate / MachineDeployment, and the Cilium CAAPH
`HelmChartProxy` (`CNI`). All placed in the
per-cluster namespace via `ClusterNamespace(tc)` — `status.namespace` if recorded, else
`cluster-<name>` (clusters created before the prefix keep their namespace named after the
cluster) — the single source of truth the controller and web UI also use.

**Three invariants validated against the live homelab — do not regress** (see
`_docs/TROUBLESHOOTING-initial-cluster.md`):
1. Cluster `controlPlaneRef` API version = `controlplane.cluster.x-k8s.io/v1alpha1` (v1alpha2
   is not served).
2. Worker NIC carries `vlan: <allocated>` — node-local templates + untagged NIC = no L2 path.
3. kubelet `feature-gates: KubeletCrashLoopBackOffMax=true,KubeletEnsureSecretPulledImages=true`
   (k8s 1.34 kubelet rejects its own config otherwise).

Also: `ProxmoxCluster` deliberately sets **no `allowedNodes`** — with node-local (local-lvm)
templates that makes capmox clone each VM onto its `sourceNode`, avoiding the cross-node-clone
failure that stranded VMs.

Worker VMs get only the boot disk (`disks.bootVolume`); there is no per-pool data disk or
post-boot script. The `KubeadmConfigTemplate` is identical for all pools — one shared
`<cluster>-worker`.

**Cluster labels → CAAPH.** `Cluster` carries `ClusterLabels(tc)`: the TenantCluster's labels
minus `app.kubernetes.io/instance` / `argocd.argoproj.io/*` / `caas.hbang.io/*` (ArgoCD's
tracking label would make ArgoCD prune the Cluster), plus `caas.hbang.io/cluster=<name>`.
`CNI` renders a HelmChartProxy (`<name>-cilium`, chart `cilium` `ciliumVersion` — bump to upgrade
all tenants) that selects only `caas.hbang.io/cluster=<name>`: a HelmChartProxy, like a CRS,
only matches Clusters in its own namespace. Values (pod CIDR) are baked in, not templated.
`takeOwnership: true` lets Helm adopt Cilium on tenants that predate CAAPH; `wait` is off
since Cilium can't go Ready before workers join.

**Cilium replaces kube-proxy** (`KubeProxyReplaced`: any CNI but `none`): `ControlPlane` then
omits Kamaji's `kubeProxy` addon, and `CNI` sets `kubeProxyReplacement: true` with
`k8sServiceHost/Port` = the Kamaji endpoint (without kube-proxy the `kubernetes` ClusterIP
doesn't work until Cilium is up), plus `l2announcements.enabled` (which requires KPR).

**LoadBalancer IPs.** `LoadBalancer` renders a ConfigMap (`<name>-cilium-lb`) holding a
`CiliumLoadBalancerIPPool` (= the network's `loadBalancerRange`) and a
`CiliumL2AnnouncementPolicy` (all LB IPs, all nodes), and a CAPI **ClusterResourceSet**
(`strategy: Reconcile`) that pushes it into the tenant. nil when there's no LB range or no
Cilium.

**Base objects.** `Base` renders `<name>-base` (ConfigMap + ClusterResourceSet, applied with the
Cluster) carrying what every tenant needs: a ClusterRoleBinding granting
`system:kubelet-api-admin` to `kube-apiserver-kubelet-client`. Kamaji doesn't create it, and
without it kubectl logs/exec/port-forward fail with `Forbidden ... nodes/proxy`. Both CRS
bundles share `resourceSet`.

**Konnectivity, always.** `ControlPlane` always adds Kamaji's Konnectivity addon (server on
`KonnectivityPort` 8132, agent DaemonSet). The API server runs on the management cluster and
can't reach tenant pod/Service IPs without it: admission webhooks and aggregated APIs time out
(a PrometheusRule write took 20s on a tenant without it). There is no opt-out.

**Metrics stack.** The worker
KubeadmConfigTemplate writes `/etc/kubeadm/patches/kubeletconfiguration+merge.yaml`
(`serverTLSBootstrap: true`) and points `joinConfiguration.patches` at it, so kubelets get CA-signed
serving certs with their IPs (new nodes only). `MetricsAddons` adds two CAAPH HelmChartProxies:
kubelet-csr-approver (approves `kubelet-serving` CSRs for `<cluster>-worker-*` nodes with IPs in the
node subnet; the controller-manager never auto-approves those) and metrics-server with secure
defaults (no `--kubelet-insecure-tls`), which the API server reaches through Konnectivity.
Nodes created before serving certs were enabled keep self-signed ones until they're replaced
(roll the MachineDeployment); metrics-server can't scrape them until then.
