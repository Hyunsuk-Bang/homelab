# image-builder

Builds the caas worker image (Ubuntu 24.04 + Kubernetes) once onto the `templates-nfs` storage
(the golden template), then publishes a host-local copy to every Proxmox node, tagged
`caas-k8s-v<version>`. The caas operator discovers templates by that tag.

## Manual run

```sh
PROXMOX_TOKEN=... ansible-playbook -i inventory main.yaml -e kubernetes_version=1.37.2
ansible-playbook -i inventory main.yaml --tags publish   # re-publish an existing golden image
```

## Automatic builds (CronJob on the management k3s)

`watch.py` runs daily at 03:00 (America/Chicago) in namespace `image-builder`. It keeps the
**newest patch of the newest 2 Kubernetes minors** built (from `dl.k8s.io/release/stable-*.txt`)
and runs the playbook for any version that isn't on every online node yet. It never deletes old
templates. Knobs (env on the CronJob): `KEEP_MINORS`, `MAX_MINOR` (e.g. `1.36` to hold back a
minor that caas/Kamaji can't run yet), `DRY_RUN`.

Files: `watch.py` (logic), `Dockerfile` (generic ansible + ssh runner,
`banghsk99/caas-image-builder`), `cronjob.yaml`, `kustomization.yaml` (ships `main.yaml`,
`inventory` and `watch.py` as a ConfigMap, so logic changes need no image rebuild).

Deploy (on k3s0): `sudo k3s kubectl apply -k <this dir>`.

One-time Secret (not in git): the root SSH key for the Proxmox nodes, their pinned host keys,
and a Proxmox API token (here reusing the operator's `proxmox-credentials`):

```sh
ssh -i ~/.ssh/ansible hbang@192.168.20.3 'K="sudo k3s kubectl"; P="$K -n caas-system get secret proxmox-credentials -o jsonpath"; $K -n image-builder create secret generic image-builder-secrets --from-file=ssh-key=/dev/stdin --from-literal=known_hosts="$(ssh-keyscan -T 5 192.168.10.10 192.168.10.11 192.168.10.12 2>/dev/null)" --from-literal=url="$($P="{.data.url}" | base64 -d)" --from-literal=tokenID="$($P="{.data.tokenID}" | base64 -d)" --from-literal=tokenSecret="$($P="{.data.tokenSecret}" | base64 -d)"' < ~/.ssh/ansible
```

Run now instead of waiting for 03:00:

```sh
sudo k3s kubectl -n image-builder create job --from=cronjob/caas-image-builder build-now
sudo k3s kubectl -n image-builder logs -f job/build-now
```
