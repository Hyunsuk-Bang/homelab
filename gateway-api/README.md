# Gateway API CRDs

`v1.6.3/` holds the standard-channel CRDs the management cluster runs (the set Cilium 1.20
requires: GatewayClass, Gateway, HTTPRoute, GRPCRoute, ReferenceGrant, BackendTLSPolicy,
TLSRoute), copied unchanged from
https://github.com/kubernetes-sigs/gateway-api/tree/v1.6.3/config/crd/standard (Apache-2.0).

Argo CD applies them (`argocd/apps/gateway-api-crds.yaml`, server-side apply, never pruned).
To upgrade: add a `vX.Y.Z/` folder, point the Application's path at it, check Cilium's
supported version first. `helm/api-gateway-crds` is the old k3s copy (v1.4.1) — don't use it here.
