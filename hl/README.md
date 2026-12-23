# hl

Switches a terminal between the homelab's Kubernetes clusters: the kubespray management
cluster (`mgmt`) and every caas tenant.

```sh
(cd hl && go install .)               # puts hl in ~/go/bin
echo 'eval "$(hl init zsh)"' >> ~/.zshrc   # for hl use / hl off (bash: hl init bash)

hl ls --probe          # clusters, their state, and whether each API server answers
hl use substrate       # this shell now talks to substrate; $HL_CLUSTER says so
hl use mgmt
hl off
hl shell hbang         # a subshell on hbang; exit to return
hl exec substrate -- k9s
kubectl --kubeconfig "$(hl path mgmt)" get nodes
```

Switching is per terminal: hl sets `KUBECONFIG` for one shell or command and never edits
`~/.kube/config`, so two terminals can be on two clusters.

## Where kubeconfigs come from

- **Tenants:** the caas UI (`caas-url`, default https://caas.hbanglab.com). `GET /api/clusters`
  lists them (caas 0.2.19-dev and later) and each cluster's kubeconfig download is the UI's
  own. hl caches them under `~/.kube/hl/<namespace>/<name>.kubeconfig` (mode 0600: they hold
  admin credentials) and re-downloads on every `use`, `shell`, `exec` and `path`. When caas
  can't be reached it uses the cached copy and says so.
- **mgmt:** used where it is, never copied: kubespray's
  `ansible/kubespray/inventory/mgmt/artifacts/admin.conf` under `~/homelab` by default, reached
  through the kube-vip address 192.168.10.25.

Settings live in `~/.config/hl/config.json` (`hl config`, `hl config set caas-url URL`,
`hl config set mgmt-kubeconfig PATH`); `HL_CAAS_URL` and `HL_MGMT_KUBECONFIG` override them.

A tenant name that exists in two namespaces needs `namespace/name`.

For a prompt that shows the cluster, in zsh: `RPROMPT='${HL_CLUSTER:+⎈ $HL_CLUSTER}'`.
