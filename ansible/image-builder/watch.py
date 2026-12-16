#!/usr/bin/env python3
"""Keeps caas worker templates built for the newest Kubernetes releases.

Desired set: the newest patch of the newest KEEP_MINORS minor versions (from dl.k8s.io),
optionally capped at MAX_MINOR (e.g. "1.36"). A version counts as published when every
online Proxmox node has a template tagged caas-k8s-v<version>. For each missing version
(newest first) it runs the image-builder playbook, which builds the golden image once and
publishes a local copy per node; the playbook skips nodes that already have one.

Old templates are never deleted. Exits non-zero if any build failed.

Env:
  PROXMOX_URL            https://192.168.10.10:8006
  PROXMOX_TOKEN_ID       e.g. root@pam!CAPI
  PROXMOX_TOKEN_SECRET   token secret
  SSH_KEY_FILE           private key for root on the Proxmox nodes (default /ssh/ssh-key)
  KNOWN_HOSTS_FILE       pinned host keys (default /ssh/known_hosts)
  PLAYBOOK_DIR           dir holding main.yaml + inventory (default /playbook)
  KEEP_MINORS            default 2
  MAX_MINOR              optional cap, e.g. 1.36
  DRY_RUN                "true": report what would be built, build nothing
"""

import json
import os
import shutil
import ssl
import subprocess
import sys
import urllib.request

TAG_PREFIX = "caas-k8s-v"
K8S_RELEASES = "https://dl.k8s.io/release"


def http_get(url, headers=None, insecure=False):
    req = urllib.request.Request(url, headers=headers or {})
    ctx = ssl._create_unverified_context() if insecure else None  # Proxmox: self-signed
    with urllib.request.urlopen(req, timeout=30, context=ctx) as resp:
        return resp.read().decode()


def parse(version):
    """'v1.35.3' -> (1, 35, 3)"""
    return tuple(int(x) for x in version.strip().lstrip("v").split("."))


def desired_versions(keep, max_minor=None):
    major, minor, _ = parse(http_get(f"{K8S_RELEASES}/stable.txt"))
    if max_minor:
        cap_major, cap_minor = (int(x) for x in max_minor.lstrip("v").split("."))
        if (major, minor) > (cap_major, cap_minor):
            major, minor = cap_major, cap_minor
    out = []
    for m in range(minor, max(minor - keep, -1), -1):
        out.append(f"v{'.'.join(map(str, parse(http_get(f'{K8S_RELEASES}/stable-{major}.{m}.txt'))))}")
    return out


def proxmox(path):
    base = os.environ["PROXMOX_URL"].rstrip("/")
    auth = f"PVEAPIToken={os.environ['PROXMOX_TOKEN_ID']}={os.environ['PROXMOX_TOKEN_SECRET']}"
    return json.loads(http_get(f"{base}/api2/json{path}", {"Authorization": auth}, insecure=True))["data"]


def published():
    """{version: {node, ...}} for templates tagged caas-k8s-v<version>."""
    out = {}
    for r in proxmox("/cluster/resources?type=vm"):
        if not r.get("template"):
            continue
        for tag in (r.get("tags") or "").split(";"):
            if tag.startswith(TAG_PREFIX):
                out.setdefault("v" + tag[len(TAG_PREFIX):], set()).add(r["node"])
    return out


def build(version):
    """Runs the playbook for version ('v1.37.2'); returns True on success."""
    key = "/tmp/ssh-key"  # ssh refuses group-readable keys, as Secret mounts are
    shutil.copyfile(os.environ.get("SSH_KEY_FILE", "/ssh/ssh-key"), key)
    os.chmod(key, 0o600)
    known_hosts = os.environ.get("KNOWN_HOSTS_FILE", "/ssh/known_hosts")
    playbook_dir = os.environ.get("PLAYBOOK_DIR", "/playbook")
    env = dict(
        os.environ,
        PROXMOX_TOKEN=os.environ["PROXMOX_TOKEN_SECRET"],
        ANSIBLE_SSH_COMMON_ARGS=f"-o UserKnownHostsFile={known_hosts} -o StrictHostKeyChecking=yes",
        ANSIBLE_FORCE_COLOR="false",
        ANSIBLE_STDOUT_CALLBACK="default",
    )
    cmd = [
        "ansible-playbook", "-i", f"{playbook_dir}/inventory", f"{playbook_dir}/main.yaml",
        "-e", f"kubernetes_version={version.lstrip('v')}",
        "-e", f"ansible_ssh_private_key_file={key}",
        "-e", f"proxmox_url={os.environ['PROXMOX_URL'].rstrip('/')}/api2/json",
        "-e", f"proxmox_username={os.environ['PROXMOX_TOKEN_ID']}",
    ]
    print(f"==> building {version}: {' '.join(cmd)}", flush=True)
    return subprocess.run(cmd, env=env).returncode == 0


def main():
    keep = int(os.environ.get("KEEP_MINORS", "2"))
    dry = os.environ.get("DRY_RUN", "").lower() == "true"

    want = desired_versions(keep, os.environ.get("MAX_MINOR") or None)
    nodes = {n["node"] for n in proxmox("/nodes") if n.get("status") == "online"}
    have = published()
    print(f"online nodes: {sorted(nodes)}")
    print(f"desired: {want}")
    for v in sorted(have, key=parse, reverse=True):
        print(f"published: {v} on {sorted(have[v])}")

    missing = [v for v in want if not nodes <= have.get(v, set())]
    if not missing:
        print("nothing to build")
        return 0
    print(f"missing: {missing}" + (" (dry run, not building)" if dry else ""))
    if dry:
        return 0

    failed = [v for v in missing if not build(v)]
    if failed:
        print(f"FAILED: {failed}", file=sys.stderr)
        return 1
    print(f"built: {missing}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
