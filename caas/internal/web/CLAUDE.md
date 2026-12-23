# internal/web

The embedded launch/list/delete web UI. Runs in the operator process as a controller-runtime
`Runnable` (`NeedLeaderElection=false`), backed entirely by the CRDs (no separate datastore).
Uses a direct (uncached) client.

`web.go` — routes (Go 1.22 `ServeMux` patterns): `GET /` (list + launch form),
`POST /clusters` (create), `GET /clusters/{ns}/{name}` (detail),
`POST .../scale` (change worker count), `POST .../delete`,
`GET .../kubeconfig` (reads the Secret from the cluster's `status.namespace`), and
`GET /api/clusters` (`api.go`: the list as JSON for tools such as `hl`, the cluster switcher in
`../hl`; status only, plus each kubeconfig's download path once the cluster has a namespace).
Unmatched paths and errors render the styled `error.html` (with a "back to clusters"
button); k8s NotFound → 404. `templates/*.html` are server-rendered via `html/template`
(`go:embed`). `layout.html` holds the shared `head` (fonts, colour tokens incl. dark mode,
base styles) and `masthead` partials; each page adds only its own styles.

Design: each cluster shows a 4-step **provisioning track** (Network → Control plane →
Workers → CNI) built by `stages()` from its conditions (done / active = first unfinished /
failed / pending / deleting), and a colour derived from its VLAN (`vlanHue`) used on the VLAN
chip and the detail page's per-host VM squares. The detail page auto-refreshes every 15s
while not Ready. `render_test.go` renders every page with sample data; set
`WEB_PREVIEW_DIR=<dir>` to write the HTML out for a visual check.

**Provenance gating:** the UI stamps `caas.hbang.io/managed-by=ui` (`LabelManagedBy`) on
clusters it creates and only allows **scale/delete on those**. Clusters without it
(GitOps-/kubectl-applied) are read-only here — shown with a `GitOps` owner badge, action
buttons hidden, and `handleScale`/`handleDelete` reject with **403** server-side (not just
hidden buttons). Kubeconfig download stays available for all.

Worker placement is hidden from the UI: the form/scale take a single **count**, and
`spreadWorkers` round-robins it across the nodes that have a template for the version,
always emitting **one pool per node (replicas may be 0)** so scale-down sets a
MachineDeployment to 0 rather than dropping it from the SSA bundle (which the controller
wouldn't prune). On scale, nodes already in the cluster **keep their template ID** (no surprise
image swap); pools on nodes that lost their template are kept at 0. `scale` preserves the
existing machine size (`workerSizeOf`).

Templates come from a `TemplateSource`: Proxmox tag discovery (`internal/proxmox`, default) or
`StaticTemplates` when `--web-node-templates` is set. The version dropdown is the discovered
versions (newest first); a warning shows on the form if none are found.

Form helpers that are **UI-only** (not in the CRD): machine **sizes**
(small/medium/large/xlarge) expand to concrete cores/mem/disk before the TenantCluster is
created; the **Kubernetes version** dropdown is validated server-side against the configured
list. CNI is fixed to cilium (not selectable). The UI never sets `spec.network`: VLAN and
subnet are always auto-allocated for UI clusters.

Configured from `cmd/main.go` flags: `--web-bind-address`, `--web-namespace`,
`--web-node-templates` (`node=templateID,...`, optional static override) and
`--web-kubernetes-versions` (only used with it). Served via the
`caas-web` NodePort (30090).
