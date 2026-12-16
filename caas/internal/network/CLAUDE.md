# internal/network

Vendor-agnostic provider that realizes a tenant's VLAN network and isolation on the
site's network controller. Only the `TenantClusterNetwork` controller calls it.

- `provider.go` — the `Provider` interface (`EnsureNetwork`/`DeleteNetwork`/`Name`) + `Spec`,
  `Ref`, `Isolation`. Declarative + idempotent; **default-deny lateral, explicit-allow** model
  (the operator never enumerates peer tenants); resources are ownership-tagged.
- `noop.go` — default when no controller is configured: logs intent, assumes out-of-band
  provisioning (the VLANs in `--network-vlan-range` must then already exist).
- `unifi.go` — UniFi impl (`Unifi`; every call goes through `pkg/unifi`) via the official Network Integration API
  (`/proxy/network/integration/v1/sites/<siteId>/networks`) with `X-API-KEY`. `UNIFI_SITE` may be
  the site UUID or the legacy name (`default`), resolved once via `GET /sites`. Creates/updates/
  deletes a `GATEWAY`-managed network named `caas-hbang-vlan-<vlan>`; adopts (and renames) legacy
  `caas-vlan-*` networks; only considers `USER_DEFINED`, non-default networks; never touches
  other names; DHCP off (no `dhcpConfiguration`). Tested against a fake API in `unifi_test.go`.

Provider is selected in `cmd/main.go` from env (`UNIFI_URL`/`UNIFI_API_KEY`/`UNIFI_SITE` →
unifi, else noop), creds from the `unifi-credentials` Secret.

- `unifi_firewall.go` — tenant isolation on the UniFi **legacy** firewall via the *classic*
  controller API (`/proxy/network/api/s/<site name>/rest/firewall{group,rule}`, same API key; the
  Integration API only covers the zone-based firewall, which this site doesn't run). Shared address
  groups `caas-hbang-tenant-subnets` / `-tenant-lb` / `-private` + fixed shared rules:
  LAN_IN 20000 accept established/related · 20001 accept tenants→tenant LB ranges · 20010–20089
  accept tenants→each `AllowInternal` target (CP VIPs tcp/6443) · 20090 drop tenants→RFC1918 ·
  LAN_LOCAL 20091 drop tenants→gateway. Internal→tenants and tenants→internet need no rule
  (default accept). A tenant joins/leaves by group membership; the last one out deletes every caas
  rule/group. Refuses an index held by an unmanaged rule. User rule indexes live at 20000+/40000+
  on this controller (2xxx is rejected). Kill switch: `UNIFI_FIREWALL=false` (chart
  `unifi.firewall`), which leaves existing rules in place. Known gap: editing a network's
  `loadBalancerRange` in place leaves the old range in the LB group until full teardown.
  Tested against a fake classic API in `unifi_firewall_test.go`.

`DeleteNetwork` takes the full `Spec` (group membership is keyed on subnet + LB range). See
`_docs/network-provider.md` for the original design.
