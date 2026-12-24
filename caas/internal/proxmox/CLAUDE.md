# internal/proxmox

Read-only discovery of worker image templates on the Proxmox cluster (`templates.go`).

`Client.Templates` reads `GET /api2/json/cluster/resources` (via `pkg/proxmox`) with the operator's existing
`PROXMOX_*` API token and returns one `Template{Node, VMID, Version}` per (node, version):
qemu templates tagged **`caas-k8s-v<version>`** on **online** nodes, highest VMID winning.
Cached 30s. `Versions` (newest first) and `ForVersion` are pure helpers.

Images are built once by `ansible/image-builder` onto the shared `templates-nas` storage
(golden template, tagged `caas-golden-k8s-v<version>` — deliberately *not* matched here) and
then copied to each node's `local-lvm` as a tagged template. Running VMs never touch NFS.
Why per-node copies: Proxmox can't clone a template onto another node's local storage
("can't clone to non-shared storage"), and node-local templates keep tenants independent of
the NFS box.
