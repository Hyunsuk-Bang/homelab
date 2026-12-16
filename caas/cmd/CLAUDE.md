# cmd

`main.go` — the operator entrypoint and dependency wiring (kubebuilder scaffold + our additions).

Builds the manager, then constructs and registers:
- the `TenantClusterReconciler` with its `ProxmoxConfig` (from `PROXMOX_*` flags/env) and the
  network allocation config (`--network-*` flags / `NETWORK_*` env: VLAN range, node supernet +
  subnet prefix, gateway/host offsets, pod/service CIDRs, DNS, control-plane VIP pool), validated
  at startup (`networkConfig` → `allocator.Config.Validate`, exits on bad config);
- the `TenantClusterNetworkReconciler` with the **network provider**: UniFi if `UNIFI_URL` +
  `UNIFI_API_KEY` are set, else `Noop`;
- the `EdgeReconciler` (with an `edge.Registry` runnable) only when `--edge-gateway` /
  `EDGE_GATEWAY` names the management Gateway (`namespace/name`);
- the **web UI** (unless `--web-bind-address` is empty), with its template source: Proxmox
  tag discovery from the `PROXMOX_*` credentials, or a static list if `--web-node-templates`
  is set.

All tunables are flags with env fallbacks (`--proxmox-*`, `--web-*`); secrets come from env
(injected from the `proxmox-credentials` / `unifi-credentials` Secrets in the deployment).
Leader election is off (single pinned replica).
