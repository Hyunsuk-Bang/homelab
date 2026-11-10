# internal/allocator

Builds `TenantClusterNetworkSpec`s. **VLAN and node subnet are allocated independently**:
the VLAN is the lowest free id in `[VLANStart, VLANEnd]`; the subnet is the lowest free
`/SubnetPrefix` block of `NodeSupernet` (nothing is derived from the VLAN id, so any VLAN
2–4009 works and tenants stay inside one declared block). Gateway, host range (worker VM IPs,
default 10–199) and load-balancer range (Cilium LB IPs, default 200–250; `LBStart/LBEnd` 0
disables it) are offsets from the subnet base and must not overlap. "Used" = the existing `TenantClusterNetwork`s, so the CRD is the single
record of allocations.

- `Config` (+ `Validate`) — operator config from `--network-*` flags. Rejects a supernet that
  overlaps pods/services/control-plane VIP pool, offsets that don't fit, etc.
- `Allocate(cfg, ref, pin, existing)` — honours `TenantCluster.spec.network` pins (validated:
  unique, a network address, offsets fit, no reserved overlap; may lie outside the ranges).
- `FromLegacy` — converts a pre-TenantClusterNetwork cluster's `status.allocation` verbatim
  (keeps `10.<vlan>.0.0/24` clusters on their addresses).
- `ValidateSpec` / `Conflict` — used by the network controller (per-object sanity and
  cross-object VLAN/subnet collisions).

Race-freedom: TenantCluster reconciles are serialized (`MaxConcurrentReconciles=1`) and the
controller lists existing networks through the uncached API reader. Pure functions, no client.
