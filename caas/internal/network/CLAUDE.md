# internal/network

Vendor-agnostic provider that realizes a tenant's VLAN network (and, later, isolation) on the
site's network controller. Only the `TenantClusterNetwork` controller calls it.

- `provider.go` — the `Provider` interface (`EnsureNetwork`/`DeleteNetwork`/`Name`) + `Spec`,
  `Ref`, `Isolation`. Declarative + idempotent; **default-deny lateral, explicit-allow** model
  (the operator never enumerates peer tenants); resources are ownership-tagged.
- `noop.go` — default when no controller is configured: logs intent, assumes out-of-band
  provisioning (the VLANs in `--network-vlan-range` must then already exist).
- `unifi.go` — UniFi impl via the official Network Integration API
  (`/proxy/network/integration/v1/sites/<siteId>/networks`) with `X-API-KEY`. `UNIFI_SITE` may be
  the site UUID or the legacy name (`default`), resolved once via `GET /sites`. Creates/updates/
  deletes a `GATEWAY`-managed network named `caas-hbang-vlan-<vlan>`; adopts (and renames) legacy
  `caas-vlan-*` networks; only considers `USER_DEFINED`, non-default networks; never touches
  other names; DHCP off (no `dhcpConfiguration`). Tested against a fake API in `unifi_test.go`.

Provider is selected in `cmd/main.go` from env (`UNIFI_URL`/`UNIFI_API_KEY`/`UNIFI_SITE` →
unifi, else noop), creds from the `unifi-credentials` Secret.

**Not yet implemented: firewall/isolation.** The `Isolation` field is plumbed through but the
UniFi provider only logs it — so VLANs give L2 separation while inter-VLAN routing still allows
tenant↔tenant. This is the designed next increment. See `_docs/network-provider.md`.
