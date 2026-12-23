# substrate-dashboard

A read-only web view of the substrate tenant's Agent Substrate install (`tenants/substrate.yaml`):
where each actor runs, how full each worker is, actor templates and their golden snapshots,
WorkerPools, SandboxConfigs and the control-plane pods. Upstream ships no UI; this calls the same
`ateapi.v1.Control` gRPC API as `kubectl ate`, pinned to the deployed v1.1.0.

## Run it locally

```sh
go run . --kubeconfig ~/.kube/substrate
# open http://127.0.0.1:8095
```

It port-forwards to a ready `ate-api-server` pod (and moves to another if that one goes away),
verifies the server against the live `servicedns.podcert.ate.dev/identity` ClusterTrustBundle, and
authenticates with a token it mints for `ate-system/ate-client`, as `kubectl ate` does without
`--token-file`. Actors and workers live in Substrate's Postgres, not etcd; WorkerPools,
SandboxConfigs, nodes and pods come from the Kubernetes API with your kubeconfig.

## Read-only, twice

The gRPC client is held as `apiReader` (`ateconn.go`), an interface of the five List calls the
page uses, so the code cannot call a write RPC. The deployed identity holds only Substrate's
global viewer role, so the server refuses one too (`PermissionDenied ... can_create_atespace`).
Run locally without flags, it borrows `ate-system/ate-client`, a bootstrap owner, as `kubectl ate`
does; pass `--token-file` with a viewer token to run as the dashboard's identity instead.

## In the tenant: https://dashboard.substrate.hbanglab.com

- `deploy/tenant.yaml`, applied by hand (the tenant has no GitOps): namespace
  `substrate-dashboard` labeled `ate.dev/api-access=true`, list-only RBAC, a projected token with
  audience `api.ate-system.svc`, and Service `substrate-dashboard-lb` pinned to 10.100.2.202.
- Substrate's global access policy grants
  `user:system:serviceaccount:substrate-dashboard:substrate-dashboard` the `viewer` role. It lives
  in Substrate's Postgres; recreate it after a reinstall:

  ```sh
  kubectl ate get access-policy --global -o yaml   # add the binding, then update access-policy
  ```

- `lan/substrate-routes.yaml` routes the hostname to 10.100.2.202 through the LAN Gateway. Argo CD
  skips its EndpointSlices; apply those by hand in the management cluster.

## Release

```sh
KO_DOCKER_REPO=docker.io/banghsk99/substrate-dashboard \
  ko build . --bare --tags vX.Y.Z --platform linux/amd64 --sbom none
```

Then pin the printed digest in `deploy/tenant.yaml` and apply it.
