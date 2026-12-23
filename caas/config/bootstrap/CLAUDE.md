# config/bootstrap

**Reference snapshot only, from the old k3s management cluster.** Today's management cluster
(kubespray + Cilium/BGP + Kamaji + Cluster API) is owned by the **homelab repo** (`~/homelab`):
kubespray from `ansible/kubespray/`, then Argo CD from `argocd/apps/` (see `argocd/README.md`).
Don't bootstrap from here.

These files were captured from the k3s cluster and are **out of date**; they no longer match
what runs:
- `cilium-values.yaml`, `cilium-bgp.yaml` — today's are `cilium-values.yaml` and
  `cilium-bgp.yaml` in `homelab/ansible/kubespray/` (the snapshot peers with 192.168.20.1, the
  k3s nodes' VLAN; today's peer is 192.168.10.1).
- `install.sh` — the k3s-era bootstrap (it reads `/etc/rancher/k3s/k3s.yaml`); it can't build
  today's cluster.

Source of truth = homelab. See `_docs/REBUILD.md`. The caas operator itself is deployed by the
homelab GitOps (`homelab/argocd/apps/caas.yaml` → `caas/charts/caas`).
