# image-builder

Builds the caas worker image (Ubuntu 24.04 + Kubernetes) once onto the `templates-nfs` storage
(the golden template), then publishes a host-local copy to every Proxmox node, tagged
`caas-k8s-v<version>`. The caas operator discovers templates by that tag.

## Manual run

```sh
PROXMOX_TOKEN=... ansible-playbook -i inventory main.yaml -e kubernetes_version=1.37.2
ansible-playbook -i inventory main.yaml --tags publish   # re-publish an existing golden image
```

## Automatic builds (CronJob on the management cluster)

`watch.py` runs daily at 03:00 (America/Chicago) in namespace `image-builder`. It keeps the
**newest patch of the newest 2 Kubernetes minors** built (from `dl.k8s.io/release/stable-*.txt`)
and runs the playbook for any version that isn't on every online node yet. It never deletes old
templates. Knobs (env on the CronJob): `KEEP_MINORS`, `MAX_MINOR` (e.g. `1.36` to hold back a
minor that caas/Kamaji can't run yet), `DRY_RUN`.

Files: `watch.py` (logic), `Dockerfile` (generic ansible + ssh runner,
`banghsk99/caas-image-builder`), `cronjob.yaml`, `kustomization.yaml` (ships `main.yaml`,
`inventory` and `watch.py` as a ConfigMap, so logic changes need no image rebuild).

Deploy, with the management kubeconfig (`export KUBECONFIG="$(hl path mgmt)"`):
`kubectl apply -k ansible/image-builder`.

One-time Secret (not in git): the root SSH key for the Proxmox nodes, their pinned host keys,
and a Proxmox API token (here reusing the operator's `proxmox-credentials`):

```sh
export KUBECONFIG="$(hl path mgmt)"
px() { kubectl -n caas-system get secret proxmox-credentials -o jsonpath="{.data.$1}" | base64 -d; }
kubectl -n image-builder create secret generic image-builder-secrets \
  --from-file=ssh-key="$HOME/.ssh/ansible" \
  --from-literal=known_hosts="$(ssh-keyscan -T 5 192.168.10.10 192.168.10.11 192.168.10.12 2>/dev/null)" \
  --from-literal=url="$(px url)" --from-literal=tokenID="$(px tokenID)" --from-literal=tokenSecret="$(px tokenSecret)"
```

Run now instead of waiting for 03:00:

```sh
kubectl -n image-builder create job --from=cronjob/caas-image-builder build-now
kubectl -n image-builder logs -f job/build-now
```
