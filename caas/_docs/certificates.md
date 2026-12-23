# Certificates in a caas tenant cluster: a walkthrough

Everything below was read from the live `konn` cluster on 2026-11-14 (Kamaji control plane on
the k3s management cluster, one Proxmox worker, Konnectivity on). Names, subjects and dates are
real. Only public certificate data was inspected; private keys stay in their Secrets.

> **Since then** the k3s management cluster was replaced by kubespray (mgmt01–03) and `konn` is
> gone. The tenant chain is Kamaji's and unchanged; where a command below says
> `sudo k3s kubectl`, use `kubectl` with the management kubeconfig (`hl path mgmt`).

---

## 1. The mental model: four roots of trust

Every TLS connection in a tenant cluster answers two questions:
**"Is this server who it claims to be?"** (server certificate, checked against a CA the client
trusts) and **"Who is this client?"** (a client certificate, or a token). Each answer traces back
to one of four roots:

```
cluster CA  "CN=kubernetes"          (konn-ca, valid to 2036)
 ├─ signs the API server's serving cert            CN=kube-apiserver
 ├─ signs client certs for: you (admin), controller-manager, scheduler,
 │    the API server when it calls kubelets, the konnectivity-server
 ├─ signs kubelet client certs   (CSR, auto-approved)        CN=system:node:<node>
 └─ signs kubelet serving certs  (CSR, approved by kubelet-csr-approver)

front-proxy CA  "CN=front-proxy-ca"  (konn-front-proxy-ca-certificate, valid to 2036)
 └─ signs CN=front-proxy-client: the API server's identity toward aggregated APIs (metrics-server)

etcd CA  "CN=Clastix CA"             (konn-datastore-certificate, valid to 2031)
 └─ Kamaji's shared etcd: signs etcd's serving certs and this tenant's etcd client cert

service-account key pair             (konn-sa-certificate: sa.key / sa.pub, not a certificate)
 └─ signs every ServiceAccount token (JWT); the API server verifies them with sa.pub
```

The cluster CA does almost everything. The other two CAs exist so that a certificate valid in
one role can't be reused in another: a front-proxy client cert can't log in to the API, and an
etcd client cert means nothing to the API server.

Kubernetes reads identity from the certificate itself: **CN = user name, O = group**.
`CN=system:node:konn-worker-…, O=system:nodes` *is* the node's user account; there is no other
user database.

## 2. Inventory

Control-plane certificates live as Secrets in namespace `konn` on the **management** cluster.
Kamaji generated them and mounts them into the control-plane pod.

| Secret (on k3s, ns `konn`) | Subject (CN / O) | Signed by | Expires | Used for |
|---|---|---|---|---|
| `konn-ca` | `kubernetes` | itself | 2036-11-07 | the cluster CA; its key signs everything in the first tree |
| `konn-api-server-certificate` | `kube-apiserver` | cluster CA | 2027-11-10 | API server serving cert (also served by konnectivity-server on :8132) |
| `konn-api-server-kubelet-client-certificate` | `kube-apiserver-kubelet-client` | cluster CA | 2027-11-10 | API server's client cert toward kubelets (exec, logs) |
| `konn-front-proxy-ca-certificate` | `front-proxy-ca` | itself | 2036-11-07 | trust root for aggregated APIs |
| `konn-front-proxy-client-certificate` | `front-proxy-client` | front-proxy CA | 2027-11-10 | API server's client cert toward metrics-server |
| `konn-sa-certificate` | (key pair) | — | — | signs / verifies ServiceAccount tokens |
| `konn-datastore-certificate` | `CN=0675eb62-…`, `O=system:masters` | etcd CA | 2036-11-14 | this tenant's client cert for the shared etcd |
| `konn-konnectivity-certificate` | `system:konnectivity-server`, `O=system:masters` | cluster CA | 2036-11-14 | konnectivity-server's client cert (TokenReview calls) |
| `konn-admin-kubeconfig` (`admin.conf`) | `kubernetes-admin`, `O=kubeadm:cluster-admins` | cluster CA | 2027-11-10 | your admin access |
| `konn-admin-kubeconfig` (`super-admin.conf`) | `kubernetes-super-admin`, `O=system:masters` | cluster CA | 2027-11-10 | break-glass access |
| `konn-controller-manager-kubeconfig` | `system:kube-controller-manager` | cluster CA | 2027-11-10 | controller-manager → API server |
| `konn-scheduler-kubeconfig` | `system:kube-scheduler` | cluster CA | 2027-11-10 | scheduler → API server |
| `konn-kubeconfig` (CAPI) | `kubernetes-admin` | cluster CA | 2027-11-10 | what CAPI, CAAPH and ClusterResourceSets use; also what you downloaded |

Certificates that live **on the worker** (the kubelet created the key, the cluster CA signed it):

| Certificate | Subject | Expires | Used for |
|---|---|---|---|
| kubelet client cert | `system:node:konn-worker-lab01-txqh7-2pskz`, `O=system:nodes` | 2027-11-14 | kubelet → API server |
| kubelet serving cert | same, SAN `DNS:konn-worker-…`, `IP:10.100.2.10` | 2027-11-14 | clients → kubelet :10250 |

The API server's serving cert lists every name and address it is reached by:

```
DNS: konn, konn.konn.svc, konn.konn.svc.cluster.local, kubernetes, kubernetes.default,
     kubernetes.default.svc, kubernetes.default.svc.cluster.local, localhost, node
IP:  172.17.0.5    the BGP LoadBalancer IP: kubectl, kubelets, Konnectivity agents
     10.96.0.1     the tenant's "kubernetes" ClusterIP: pods (KUBERNETES_SERVICE_HOST)
     10.43.96.40   the konn Service's ClusterIP on the management cluster
     127.0.0.1     controller-manager and scheduler in the same pod
```

If a client reaches the API server by an address *not* in this list, TLS verification fails.
That is why the LoadBalancer IP has to be known before the certificate is issued, and one reason
Kamaji assigns the endpoint first.

---

## 3. Walkthroughs, connection by connection

### A. You → API server (`kubectl`)

```
kubectl ──TLS──► 172.17.0.5:6443
   1. server sends CN=kube-apiserver (SAN includes 172.17.0.5)
      kubectl verifies it with certificate-authority-data in your kubeconfig = the cluster CA
   2. kubectl sends its client cert CN=kubernetes-admin, O=kubeadm:cluster-admins
      API server verifies it with --client-ca-file=/etc/kubernetes/pki/ca.crt (cluster CA)
   3. authentication done: user "kubernetes-admin", group "kubeadm:cluster-admins"
   4. authorization (--authorization-mode=Node,RBAC): the ClusterRoleBinding
      kubeadm:cluster-admins → cluster-admin allows everything
```

**admin vs super-admin.** `kubernetes-admin` gets its power from an RBAC binding, which you can
delete to cut it off. `kubernetes-super-admin` is in group `system:masters`, which skips RBAC
entirely and cannot be revoked short of rotating the CA. Use super-admin only for emergencies.
There is no revocation list for client certificates: a leaked admin kubeconfig works until it
expires (2027-11-10) or its group binding is removed.

### B. Inside the control-plane pod, and down to etcd

**Controller-manager and scheduler → API server.** They run in the same pod and connect to
`https://127.0.0.1:6443` with their own client certs (`CN=system:kube-controller-manager`,
`CN=system:kube-scheduler`). Default RBAC gives those exact user names their permissions.

**API server → etcd.** Kamaji runs one shared etcd (`kamaji-etcd-0..2` in `kamaji-system`) for
all tenants:

```
--etcd-servers=https://kamaji-etcd-{0,1,2}.kamaji-etcd.kamaji-system.svc...:2379
--etcd-cafile=…/etcd/ca.crt          verify etcd's serving cert   (etcd CA "Clastix CA")
--etcd-certfile=…/etcd/server.crt    our client cert, CN=0675eb62-…
--etcd-prefix=/0675eb62-8cfa-43cb-8317-c4a774cbe527
```

Each tenant writes under its own key prefix and presents its own client cert. Despite its file
name, `server.crt` is the tenant's **client** certificate for etcd. The etcd CA is separate from
the cluster CA, so nothing signed for the tenant API can talk to etcd.

### C. A worker joins: bootstrap token → kubelet client certificate

The kubelet starts with no certificate. Cloud-init (CAPI's bootstrap data) gives it two things:
a **bootstrap token** (a short-lived shared secret) and the **cluster CA** to pin the API server.

```
1. kubelet ──TLS──► 172.17.0.5:6443, verifies CN=kube-apiserver against the pinned cluster CA
2. authenticates with the bootstrap token  → user system:bootstrap:k28018
   (--enable-bootstrap-token-auth=true; this identity can do little more than submit a CSR)
3. creates a CSR: signer kubernetes.io/kube-apiserver-client-kubelet
                  subject CN=system:node:konn-worker-lab01-txqh7-2pskz, O=system:nodes
4. controller-manager's CSR approver auto-approves it ("AutoApproved")
5. controller-manager signs it with --cluster-signing-cert-file / -key-file (cluster CA)
6. kubelet downloads the cert and from then on authenticates as system:node:<its name>
```

The **Node authorizer** (the `Node` in `--authorization-mode=Node,RBAC`) then limits each kubelet
to its own Node object and the pods, secrets and volumes of pods bound to it. A compromised node
can't read another node's secrets. The `CertificateSubjectRestriction` admission plugin rejects
any client-cert CSR asking for group `system:masters`.

The kubelet renews this certificate itself (kubeadm turns on `rotateCertificates`): a new CSR,
auto-approved the same way, before expiry.

You can see both joins in `kubectl get csr`: requester `system:bootstrap:50bob1` for the old
worker and `system:bootstrap:k28018` for its replacement.

### D. The kubelet's serving certificate (port 10250)

Before caas changed anything, the kubelet made its own self-signed serving certificate without
IP SANs. Nothing could verify it. caas now adds `serverTLSBootstrap: true` on every tenant:

```
1. kubelet creates a CSR: signer kubernetes.io/kubelet-serving
                          subject CN=system:node:<node>, O=system:nodes
                          SANs DNS:konn-worker-lab01-txqh7-2pskz, IP:10.100.2.10
2. controller-manager does NOT approve kubelet-serving CSRs (by design: a serving cert
   asserts "this IP is mine", so a bad node could claim someone else's address)
3. kubelet-csr-approver checks: requester == the node in the CN, name matches
   ^konn-worker-.+$, every IP inside 10.100.2.0/24 → approves ("kubelet-serving cert validated")
4. controller-manager signs it with the cluster CA
5. kubelet serves it on :10250 (issuer=CN=kubernetes)
```

Until step 5 the kubelet serves no certificate at all (it does not fall back to a self-signed
one), so the approver must stay running; renewals need it too. Details and the decision record:
`tenant-addons.md`.

### E. API server → kubelet (`kubectl exec`, `logs`, `port-forward`)

```
API server ──(Konnectivity tunnel; every tenant has it)──► 10.100.2.10:10250
   client side:  API server presents CN=kube-apiserver-kubelet-client
                 (--kubelet-client-certificate / --kubelet-client-key)
                 kubelet verifies it against its client CA = cluster CA
   authorization: kubelet asks the API server "may kube-apiserver-kubelet-client
                 create nodes/proxy?" (a SubjectAccessReview). The ClusterRoleBinding
                 caas:apiserver-kubelet-client → system:kubelet-api-admin says yes.
   server side:  the API server does NOT verify the kubelet's serving cert,
                 because --kubelet-certificate-authority is not set
```

That last line explains why `exec` worked even when the kubelet had a useless self-signed
certificate, while metrics-server, which does verify, failed with
`x509: … doesn't contain any IP SANs`.

### F. Pods → API server: the CA bundle and ServiceAccount tokens

Every pod gets, via a projected volume at `/var/run/secrets/kubernetes.io/serviceaccount/`:

- **`ca.crt`**: the cluster CA, published by the controller-manager (`--root-ca-file`) as the
  `kube-root-ca.crt` ConfigMap in every namespace. With it, a pod verifies the API server at
  `10.96.0.1:443`; that IP is in the API server's SANs.
- **`token`**: a JWT, not a certificate. The API server signs it with `sa.key`
  (`--service-account-signing-key-file`) and checks it with `sa.pub` (`--service-account-key-file`).
  It names the pod's ServiceAccount, has an issuer
  (`--service-account-issuer=https://kubernetes.default.svc.cluster.local`) and an audience,
  expires (about an hour, refreshed by the kubelet), and becomes invalid when the pod is deleted.

So pods authenticate with **tokens**, not client certificates, and trust the API server through
the **cluster CA**. The controller-manager uses `sa.key` too, and `--use-service-account-credentials`
gives each of its controllers its own ServiceAccount, so their actions show up separately in RBAC
and audit logs.

### G. Konnectivity: three separate hops

```
                    (a) TLS + token                   (b) unix socket            (c) end-to-end TLS
konnectivity-agent ═══════════════► konnectivity-server ◄────── kube-apiserver ─────────────► target
 (pod on the worker)   172.17.0.5:8132    (sidecar, same pod)                              (kubelet, webhook,
                                                                                            metrics-server)
```

**(a) agent → server.**
- **The agent verifies the server:** with `--ca-cert=…/serviceaccount/ca.crt` (the cluster CA).
  The server presents `--cluster-cert=/etc/kubernetes/pki/apiserver.crt`, the *API server's*
  certificate, which already has `172.17.0.5` in its SANs.
- **The server verifies the agent:** the agent sends a projected ServiceAccount token with
  `audience: system:konnectivity-server` and a 1-hour lifetime. Because of the audience, this
  token is useless against the normal API.
- **How that check works:** the server sends the token to the API server (TokenReview) and checks
  it belongs to ServiceAccount `kube-system/konnectivity-agent`
  (`--agent-namespace`, `--agent-service-account`, `--authentication-audience`).
- **The server's own credentials for that call:** `konn-konnectivity-kubeconfig` with client cert
  `CN=system:konnectivity-server, O=system:masters`.

**(b) API server → server.** No TLS. The two containers share a unix socket
(`/run/konnectivity/konnectivity-server.socket`), named in the egress-selector config:

```yaml
egressSelections:
- name: cluster                 # traffic to nodes, pods and Services
  connection:
    proxyProtocol: GRPC
    transport: {uds: {udsName: /run/konnectivity/konnectivity-server.socket}}
```

**(c) API server → target.** The tunnel carries opaque bytes. The TLS session is the API server's
own, with the same certificates as hops E, H and I. Konnectivity never sees inside it.

### H. API server → metrics-server (an aggregated API)

`kubectl top` calls `/apis/metrics.k8s.io/…` on the API server, which forwards to metrics-server
(through Konnectivity on `konn`):

```
API server ──TLS──► metrics-server
   client side: API server presents CN=front-proxy-client (signed by the front-proxy CA)
                (--proxy-client-cert-file / --proxy-client-key-file)
                and adds headers naming the real user: X-Remote-User: kubernetes-admin, X-Remote-Group: …
   metrics-server trusts those headers only because the client cert chains to the front-proxy CA
                (published in kube-system/extension-apiserver-authentication) and its CN is in
                --requestheader-allowed-names=front-proxy-client
   server side: metrics-server serves a self-generated cert (--cert-dir=/tmp), and the APIService
                has insecureSkipTLSVerify: true (the chart default), so the API server does NOT
                verify metrics-server
```

The front-proxy CA exists because those headers let the API server act for any user. Anyone who
could present a trusted front-proxy client cert could impersonate cluster-admin to every
aggregated API. Keeping that CA separate from the cluster CA means an ordinary client cert can't
do it.

### I. API server → admission webhooks (the general pattern)

A webhook configuration carries its own trust anchor:

```yaml
clientConfig:
  service: {namespace: ingress-nginx, name: ingress-nginx-controller-admission, port: 443}
  caBundle: <base64 CA that signed the webhook's serving cert>
```

The API server dials the Service (through Konnectivity on `konn`), checks the webhook's serving
cert against `caBundle`, and expects the SAN `<service>.<namespace>.svc`. The webhook's
certificate usually comes from the tool itself or from cert-manager, never from the cluster CA.
This is per-webhook trust, separate from everything above.

### J. metrics-server → kubelets

metrics-server calls `https://10.100.2.10:10250/metrics/resource`:

- **It verifies the kubelet's serving cert** against the cluster CA (from its ServiceAccount
  `ca.crt`). That works now that step D produced a CA-signed cert with the node IP.
- **It authenticates** with its ServiceAccount token.
- **The kubelet authorizes** it with a SubjectAccessReview: `nodes/metrics` is allowed by the
  chart's ClusterRole.

### K. The management side

- **CAPI, CAAPH, ClusterResourceSets:** they reach the tenant with `konn-kubeconfig`
  (`kubernetes-admin`, server `https://172.17.0.5:6443`). That's why the web UI's "download
  kubeconfig" hands out admin credentials.
- **Kamaji** uses the admin kubeconfig to install CoreDNS and the konnectivity-agent.
- **The k3s management cluster has its own, unrelated CA.** Nothing in a tenant trusts it,
  and vice versa.

---

## 4. Lifetimes and renewal

| What | Lifetime | Renewed by |
|---|---|---|
| cluster CA, front-proxy CA | 10 years (2036) | manual CA rotation (disruptive: every client must get the new CA) |
| etcd CA | to 2031 | Kamaji's etcd installation |
| control-plane leaf certs and kubeconfigs | ~1 year (2027-11-10) | Kamaji, which owns these Secrets. Check it renews them well before then |
| konnectivity client cert, etcd client cert | 10 years (2036) | Kamaji |
| kubelet client cert | 1 year | the kubelet: new CSR, auto-approved |
| kubelet serving cert | 1 year | the kubelet: new CSR, **needs kubelet-csr-approver running** |
| ServiceAccount tokens | ~1 hour, bound to the pod | the kubelet refreshes them |
| your downloaded kubeconfig | until 2027-11-10 | download a new one after Kamaji renews |

## 5. Things worth knowing (and possible hardening)

1. **The API server doesn't verify kubelets** (no `--kubelet-certificate-authority`). Now that
   kubelets on Konnectivity clusters have CA-signed serving certs, this could be turned on there
   with Kamaji's API server extra-args.
2. **The API server doesn't verify metrics-server** (`insecureSkipTLSVerify: true` on the
   APIService). Fixing it means giving metrics-server a real serving cert (cert-manager or the
   chart's TLS options) and a `caBundle`.
3. **Two identities are in `system:masters`:** the super-admin kubeconfig and the
   konnectivity-server's client cert. Both skip RBAC and can't be revoked without rotating the CA.
4. **Client certs can't be revoked.** Every copy of an admin kubeconfig (`~/.kube/*.kubeconfig`,
   the `./kubeconfig` you used) is valid until 2027-11-10. Keep them `chmod 600` and out of git.
   To cut off `kubernetes-admin`, delete the `kubeadm:cluster-admins` binding.
5. **Outside Kubernetes**, the operator and capmox talk to the Proxmox API and UniFi without
   verifying their self-signed certificates (`InsecureSkipVerify`). That's a homelab shortcut and
   the weakest TLS link in the chain.

## 6. Inspecting it yourself

```sh
# a control-plane cert (management cluster; public part only)
sudo k3s kubectl -n konn get secret konn-api-server-certificate -o jsonpath='{.data.apiserver\.crt}' \
  | base64 -d | openssl x509 -noout -subject -issuer -enddate -ext subjectAltName

# what the API server presents
echo | openssl s_client -connect 172.17.0.5:6443 2>/dev/null | openssl x509 -noout -subject -ext subjectAltName

# what a kubelet presents
echo | openssl s_client -connect 10.100.2.10:10250 2>/dev/null | openssl x509 -noout -subject -issuer -ext subjectAltName

# who you are, according to your kubeconfig
grep client-certificate-data ~/.kube/konn.kubeconfig | awk '{print $2}' | base64 -d | openssl x509 -noout -subject

# certificate requests and who approved them (tenant)
kubectl get csr -o 'custom-columns=SIGNER:.spec.signerName,REQUESTOR:.spec.username,STATUS:.status.conditions[0].type,BY:.status.conditions[0].reason'

# the control plane's certificate flags (management cluster)
sudo k3s kubectl -n konn get pod -l kamaji.clastix.io/name=konn -o jsonpath='{.items[0].spec.containers[0].args}' | tr ',' '\n' | grep -E 'cert|key|ca'
```
