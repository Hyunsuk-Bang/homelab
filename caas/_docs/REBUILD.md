# Rebuilding the management cluster

The management cluster (kubespray + Cilium/BGP + Kamaji + Cluster API) is **owned by the homelab
repo** (`~/homelab`), not this one. Don't reconstruct it here — use:

- `homelab/ansible/kubespray/` — the cluster itself: three nodes (mgmt01–03,
  192.168.10.20–22), each control plane + etcd + worker, API at the kube-vip address
  192.168.10.25:6443. No CNI and no kube-proxy from kubespray. Its README has the playbook
  run; the admin kubeconfig lands in `inventory/mgmt/artifacts/admin.conf` (git-ignored).
- `homelab/argocd/` — Argo CD, installed once by hand (`argocd/README.md`), then the app of apps
  `argocd/apps/root.yaml` syncs everything in `argocd/apps/`: Cilium (with
  `ansible/kubespray/cilium-values.yaml`), Gateway API CRDs, the Cluster API Operator and core
  provider, cert-manager issuers, ExternalDNS, the edge and LAN Gateways, and caas.
- `homelab/ansible/kubespray/cilium-bgp.yaml` — the Cilium BGP / LoadBalancer config (cluster
  ASN 65200 ↔ UniFi ASN 65100, peer 192.168.10.1). **The UniFi router needs the matching BGP
  peer**, else LoadBalancer IPs, including the Kamaji control-plane VIPs (172.17.x), are
  unreachable and tenant `kubeadm join` fails.
- Not in Argo CD yet (`argocd/README.md` lists them): kube-vip (kubespray static pods), Kamaji
  (Helm; the image is built by `.github/workflows/kamaji.yaml`), and the Cluster API providers
  other than core (`clusterctl`).

This repo only owns the **caas operator** layer, which the homelab deploys via Argo CD
(`argocd/apps/caas.yaml` → `caas/charts/caas`). The operator replaces the old
`homelab/management-helm`.

## caas-specific steps on a fresh cluster (after the homelab bootstrap)
1. Nothing to build: CI publishes `banghsk99/caas:<VERSION>` to Docker Hub and pins the tag in
   `argocd/apps/caas.yaml` (see `../CLAUDE.md`, Build & deploy).
2. Ensure `caas-system` has the `proxmox-credentials` + `unifi-credentials` Secrets (not in Git).
3. Argo CD syncs the `caas` app, CRDs included.
4. Tenants: apply a `TenantCluster` (`config/samples/caas_v1alpha1_tenantcluster.yaml`, or the
   homelab's `tenants/`) or launch one from the UI. VLANs and subnets are allocated from the
   operator's `--network-*` settings (`network.vlanRange` in `argocd/apps/caas.yaml`); there is
   no pool object to create.

`config/bootstrap/` holds Cilium/BGP values captured from the old k3s cluster: out of date, kept
only as history.
