# pkg

API clients, written in the same style as capi-pve's `pkg/proxmox`. Keep new API calls in this
shape rather than hand-rolling `http.NewRequest` in `internal/`.

- **Calls follow the API path.** A root client gives scoped clients for each path segment
  (`px.Node("lab01").Qemu("109").Clone(ctx, opts)`, `uc.Site(id).Network(netID).Get(ctx)`).
  A plural method on the parent lists (`nc.Tasks`, `sc.Networks`). A singular one scopes to one
  object.
- **One `Do(ctx, req, out)` per API** sets auth, unwraps the response envelope and returns a
  typed `*APIError`; use `IsNotFound(err)` instead of checking status codes.
- **Typed options**: `XxxOptions` structs encode their own form or query values. Zero means
  "don't send".
- `New(url, creds..., opts...)`: `WithHTTPClient` overrides the default client (15s timeout,
  TLS verification off for self-signed certs).
- Request URLs are logged at slog debug level only.

`proxmox/` is a copy of capi-pve's SDK without `convert.go` (capi-pve API types) and without the
CEL filters/selectors (unused here; they'd add `cel.dev/cel-go`). caas only calls
`Cluster().Resources` (`internal/proxmox`). Port fixes both ways.

`unifi/`: Integration API (`New(controllerURL, apiKey)`, `Info`, `Sites`/`Site`, `Networks`/
`CreateNetwork`/`Network`; `Collect` pages through any list) and the classic API
(`Classic(siteName)`: firewall groups and rules, `{meta,data}` envelope, `meta.rc != "ok"` →
`*APIError`). `internal/network` is the only caller.

`../shortcuts/` are manual scripts against the real controllers (credentials from the same env
vars as the operator). The UniFi one creates and deletes a VLAN 50 network, and the Proxmox one
clones, starts and deletes a VM.
