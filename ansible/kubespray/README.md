# Management cluster (kubespray)

Replaces the k3s management cluster. Three nodes (mgmt01-03, 192.168.10.20-22), each
control plane + etcd + worker. API at https://192.168.10.25:6443 (kube-vip, ARP).

- kubespray v2.32.0, Kubernetes 1.36.4, containerd, etcd on the hosts
- No CNI and no kube-proxy from kubespray: Cilium is installed with Helm afterwards
  (`cilium-values.yaml`)

## Run

    git clone --depth 1 --branch v2.32.0 https://github.com/kubernetes-sigs/kubespray.git ~/kubespray
    cd ~/kubespray && uv venv --python 3.13 .venv && . .venv/bin/activate && uv pip install -r requirements.txt
    ansible-playbook -i ~/homelab/ansible/kubespray/inventory/mgmt/hosts.yaml cluster.yml -b

The admin kubeconfig lands in `inventory/mgmt/artifacts/admin.conf`, and generated
secrets in `inventory/mgmt/credentials/`. Both are git-ignored; never commit them.
