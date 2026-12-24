# caas

Self-service Kubernetes cluster-as-a-service. A kubespray **management cluster** runs Kamaji
(hosted control planes) + Cluster API; each tenant cluster's **workers are Proxmox VMs**.
A single Go operator (controller-runtime) + embedded web UI launches/lists/deletes clusters.

One `TenantCluster` CR → the operator generates a cluster-scoped `TenantClusterNetwork`
(VLAN + node subnet, allocated independently from `--network-*` config), which a second
controller realizes on UniFi; then it creates a per-cluster namespace, renders the CAPI bundle
(Kamaji CP + Proxmox workers), and installs the CNI (Cilium via a CAAPH `HelmChartProxy`,
replacing kube-proxy) plus a ClusterResourceSet giving Cilium the network's LoadBalancer IP range
(announced on the node VLAN via ARP).
Delete reverses it all; the network (and its VLAN/subnet claim) goes last.

With `--edge-gateway`, tenants that set `spec.ingress.hostnames` can publish apps: an HTTPRoute in
the tenant attached to `caas-edge/edge` is copied onto the management cluster's internet-facing
Gateway, with backends kept pointed at the Services' live LoadBalancer IPs (`internal/edge`).

With `DNS_DOMAIN` (env only, chart `dns.domain`), each API server also gets the name
`api-<name>.<domain>`: a cert SAN (Kamaji reissues the certificate from the same CA) and an
`external-dns.kubernetes.io/hostname` annotation on its LoadBalancer Service, both through the
KamajiControlPlane's `spec.network`. `controlPlaneEndpoint` stays the IP.

With `STORAGE_NETWORK_VLAN` + `STORAGE_NETWORK_IP_POOL` (env only, chart `storageNetwork`), tenants
that set `spec.storageNetwork` get a second worker NIC (`net1`) on that unrouted VLAN, addressed
from a GlobalInClusterIPPool the chart creates, plus a per-node iSCSI initiator name
`iqn.2026-12.io.hbang.caas:<cluster>:<hostname>` (the worker image ships one name for every
clone). Their worker templates are named after a hash of their spec, so changing a pool rolls its
workers instead of failing on CAPMOX's immutable ProxmoxMachineTemplate. Other tenants keep the
fixed names and render exactly as before.

## Layout
- `api/v1alpha1/` — CRDs (`TenantCluster`, `TenantClusterNetwork`)
- `internal/controller/` — the reconcilers (TenantCluster orchestrates; TenantClusterNetwork owns UniFi;
  Edge publishes tenant HTTPRoutes)
- `internal/edge/` — edge logic: grants, the published-object plan, tenant connections
- `internal/allocator/` — VLAN + node subnet allocation (independent)
- `internal/render/` — renders the CAPI object bundle
- `internal/network/` — vendor-agnostic VLAN/firewall provider (UniFi + noop)
- `internal/proxmox/` — discovers per-node worker templates by tag (`caas-k8s-v<version>`)
- `internal/web/` — embedded launch/list/delete UI
- `pkg/proxmox/`, `pkg/unifi/` — API clients in capi-pve's style; all Proxmox/UniFi calls go
  through them (see `pkg/CLAUDE.md`)
- `cmd/` — entrypoint + wiring
- `charts/caas/` — the Helm chart the homelab deploys through Argo CD (`argocd/apps/caas.yaml`);
  `config/deploy/caas.yaml` is the older self-contained manifest, kept for reference

## Build & deploy
`make build` / `make manifests` / `make test`. Releases go through CI
(`.github/workflows/caas.yaml`, GitHub-hosted runners): bump `VERSION` in the same commit as the
change and push to `master`. CI runs the tests, builds `banghsk99/caas:<VERSION>` (linux/amd64,
`Dockerfile.prebuilt`), pushes it to Docker Hub and commits the tag to `argocd/apps/caas.yaml`;
Argo CD rolls it out, CRDs included. An existing tag is never rebuilt, so a push without a
`VERSION` bump only runs the tests.

Worker images: `ansible/image-builder` builds once onto the `templates-nas` storage (NFS on
the TrueNAS box, 192.168.10.30) and publishes a tagged local copy to every Proxmox node; the operator discovers
them by tag. A daily CronJob (`image-builder` namespace, `ansible/image-builder/watch.py`) keeps
the newest patch of the newest 2 Kubernetes minors built — see `ansible/image-builder/README.md`.

## Key facts
- Management cluster: kubespray, mgmt01–03 (192.168.10.20–22), API at the kube-vip address
  192.168.10.25:6443 (`ansible/kubespray/`). Kubeconfig:
  `ansible/kubespray/inventory/mgmt/artifacts/admin.conf` (git-ignored), or `hl path mgmt`
  (`../hl`). It replaced a k3s cluster; the k3s nodes (192.168.20.3–5,
  `ssh hbang@192.168.20.3`) are gone, so don't use them.
- "Kamaji" = the upstream hosted-control-plane provider; not part of this project's name.
- Detailed history & fixes in `_docs/` (esp. `TROUBLESHOOTING-initial-cluster.md`).
