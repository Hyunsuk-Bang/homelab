# internal/edge

Publishes tenant HTTPRoutes on the management cluster's internet-facing Gateway (the "edge":
Cloudflare Tunnel → cloudflared → Cilium Gateway, see `~/homelab/edge/`). The reconciler is
`internal/controller/edge_controller.go`; this package is its pure logic plus the tenant
connection registry.

## How a tenant publishes an app
1. Admin grants hostnames on the TenantCluster: `spec.ingress.hostnames` (exact, or `*.domain`
   = any name ending in `.domain`). A hostname granted to two clusters goes to the older one.
2. In the tenant, the app's Service is `type: LoadBalancer`, and an HTTPRoute attaches to the
   Gateway `caas-edge/edge` (GatewayClass `caas-edge`, controller `caas.hbang.io/edge`) with
   its hostnames and backendRefs.
3. The edge writes into the tenant's management namespace (`cluster-<name>`, or older clusters' `<name>`): an HTTPRoute on the
   management Gateway (`--edge-gateway`) with the granted hostnames and copied `matches`, and per
   backend Service+port a selectorless Service plus an EndpointSlice holding the Service's live
   LoadBalancer IP. Endpoints are `ready` only while the tenant is reachable and the Service has
   a ready endpoint. Results go back as the route's `Accepted`/`ResolvedRefs` status, the
   Gateway's status (attached routes), and the TenantCluster's `EdgeReady` + `status.edge`.

The tenant's DNS name still needs a Cloudflare tunnel public hostname pointing at the management
Gateway; the edge doesn't manage Cloudflare.

## Files
- `edge.go`: constants (names, labels, field owner), `Config`, `ParseGatewayRef`, `objectName`.
- `hostnames.go`: `covers` (Gateway API suffix rule), `ResolveGrants` (conflicts, older wins).
- `routes.go`: `AttachedToEdge`, `ParseRoute` (unstructured → `Route`).
- `plan.go`: `Build(Config, Tenant) Plan` — desired management objects + per-route results.
  No I/O; covered by `edge_test.go`.
- `status.go`: route/Gateway/GatewayClass status writers; each returns false when unchanged so
  status writes can't loop through the watches.
- `tenant.go`: the tenant-side objects (namespace, GatewayClass, Gateway) and the embedded
  Gateway API CRDs (`crds/`, v1.6.3 standard: GatewayClass, Gateway, HTTPRoute), which are
  installed only when missing and never upgraded.
- `registry.go`: one controller-runtime `cluster.Cluster` per tenant from its CAPI kubeconfig
  Secret (`<cluster>-kubeconfig`, key `value`), rebuilt when the Secret's resourceVersion
  changes; `Reachable` is the liveness check (cached reads keep answering when a tenant dies).

## Rules
- Gateway API objects are unstructured (no `sigs.k8s.io/gateway-api` dependency), like render.
- Only same-namespace `Service` backends of type LoadBalancer; filters, timeouts and other rule
  fields are dropped and reported in `ResolvedRefs`' message rather than silently ignored.
- Management objects carry `app.kubernetes.io/managed-by=caas-edge` plus the cluster's two
  ownership labels; stale ones are pruned by those labels. No ownerRefs (cross-namespace).
- EndpointSlices carry `endpointslice.kubernetes.io/managed-by=edge.caas.hbang.io` so the
  EndpointSlice controller never touches them.
