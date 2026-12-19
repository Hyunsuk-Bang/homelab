# Argo CD (management cluster)

Argo CD runs on the kubespray management cluster (mgmt01-03) and deploys from this repo's
`master` branch. Every file in `apps/` is an Application; `apps/root.yaml` is the app of apps
that syncs them (itself included).

| Application | Source | Sync |
|---|---|---|
| `root` | `argocd/apps/` | automated, prune |
| `argocd` | argo-helm `argo-cd` 10.20.12 + `argocd/values.yaml` | automated, prune |
| `caas` | `caas/charts/caas` (image tag in `apps/caas.yaml`) | automated, prune |
| `edge` | `edge/` (Gateway, cloudflared) | automated, prune |
| `gateway-api-crds` | `gateway-api/v1.6.3/` | automated, **never prunes** |
| `cilium` | `cilium` 1.20.5 + `ansible/kubespray/cilium-values.yaml` | automated, **never prunes** (CNI) |
| `bpf-simulator` | github.com/Hyunsuk-Bang/bpf_simulator `k8s/helm-chart` → cluster **hbang** | automated, prune |
| `cluster-api-operator` | `cluster-api-operator` 0.30.1, operator only (no providers yet) | automated, **never prunes** |
| `capi-providers` | `capi-providers/` (provider resources for the operator): core so far | automated, **never prunes** |
| `external-dns` | `external-dns` 1.24.0 + UniFi webhook 0.11.0: LAN records for `*.hbanglab.com` in the UniFi gateway | automated, prune (records: sync, deletes its own stale records) |
| `cert-manager-issuers` | `cert-manager/`: Let's Encrypt ClusterIssuers (DNS-01, Cloudflare) and the `*.hbanglab.com` certificate | automated, prune |

Left out on purpose (installed by other tools): kube-vip (kubespray static pods), the Cluster
API providers other than core and cert-manager (`clusterctl`), Kamaji (Helm, for now). Core
Cluster API is managed by the Cluster API Operator from `capi-providers/`; the other providers
move there one at a time. Don't run `clusterctl upgrade` against this cluster any more.

## UI

LAN only: https://argocd.hbanglab.com (LoadBalancer IP 172.17.255.11, announced over BGP;
certificate `*.hbanglab.com` from Let's Encrypt).
Log in with GitHub (Dex). Only the GitHub accounts named in `configs.rbac` in `values.yaml` get a
role; any other account can log in but sees nothing. CLI: `argocd login argocd.hbanglab.com --sso`.

The local `admin` user is still enabled while GitHub login is new. Its initial password:

```
kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d; echo
```

## Bootstrap (fresh cluster)

```
helm repo add argo-cd https://argoproj.github.io/argo-helm
helm install argocd argo-cd/argo-cd --version 10.20.12 -n argocd --create-namespace \
  -f argocd/values.yaml
kubectl apply -f argocd/apps/root.yaml
```

From then on, change things by pushing to `master`.

## Tenant clusters

Argo CD deploys into tenant clusters registered as cluster Secrets (`argocd/cluster-<name>`,
label `argocd.argoproj.io/secret-type: cluster`), created by hand: a token for an `argocd-manager`
ServiceAccount (cluster-admin) in the tenant's `kube-system`, like `argocd cluster add` makes.
Registered: `hbang` (https://172.17.0.2:6443).

## Secrets

Nothing secret is in Git (this repo is public). Created by hand and referenced by name:
`caas-system/proxmox-credentials`, `caas-system/unifi-credentials`, `edge/cloudflared-token`, `external-dns/unifi-dns-secret`
(key `UNIFI_API_KEY`: a copy of the `apiKey` in `caas-system/unifi-credentials`; rotate both together),
`cert-manager/cloudflare-api-token` (key `api-token`: Zone:DNS:Edit + Zone:Zone:Read on `hbanglab.com` only),
`argocd/argocd-dex-github` (keys `clientID`, `clientSecret` of the GitHub OAuth App; label
`app.kubernetes.io/part-of: argocd`).
Argo CD doesn't track them, so it never prunes them.
