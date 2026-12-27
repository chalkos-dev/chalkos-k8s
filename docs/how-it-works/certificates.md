---
title: "Kubernetes certificates"
description: "The Kubernetes CAs and keys each node receives, the certificates a control plane and the kubelets run on, admin kubeconfigs, the rotations of the CAs and keys, revocation through retired names, and the cluster registry's TLS"
---

# Kubernetes certificates

A Kubernetes cluster on chalkos takes its CAs and keys from the cluster's secrets file instead of
`kubeadm init`. Each node receives its part as materials, and a control plane issues its own
certificates from the CAs among them at every boot. The `certificates` block of a control plane's
`chalkctl status` lists both, here from the lab of the end-to-end tests:

```text
certificates:
  node                       expires 2027-12-07
  cluster CA                 expires 2126-01-01
  material ca                expires 2036-12-04
  material etcdCA            expires 2036-12-04
  material frontProxyCA      expires 2036-12-04
  material kubeletServingCA  expires 2036-12-04
  material nodeIssuer        expires 2126-01-01
  apiserver                  expires 2027-12-07
  apiserver-etcd-client      expires 2027-12-07
  apiserver-kubelet-client   expires 2027-12-07
  etcd-peer                  expires 2027-12-07
  etcd-server                expires 2027-12-07
  front-proxy-client         expires 2027-12-07
```

The `material` lines are the node's materials, and the last six are the control plane's own
certificates, which the image names in `chalkos.certificates`. The line `control plane: current`
of the Kubernetes section says that the API server and etcd serve those certificates and the API
server answers ready.
[Certificates and kubeconfigs](course/certificates-and-kubeconfigs.md), a chapter of the course,
shows what comes from each CA and steps through a control plane's certificates from a boot to
their renewal.

## The CAs and keys of a cluster come from the secrets file

The k8s images declare four CAs and two keys as managed materials, beside the cluster CA and the
node issuer that [Certificates](https://chalkos.dev/how-it-works/node/certificates/) describes.
`chalkctl secrets sync` generates them into the secrets file:

```text
$ chalkctl secrets sync --cluster lab
lab  ca                 x509-ca, CN kubernetes          generated
lab  encryptionKey      named-symmetric-key, 32 bytes   generated
lab  etcdCA             x509-ca, CN etcd-ca             generated
lab  frontProxyCA       x509-ca, CN front-proxy-ca      generated
lab  kubeletServingCA   x509-ca, CN kubelet-serving-ca  generated
lab  serviceAccountKey  signing-key, ecdsa-p256         generated
lab.json: store version 1 → 2
```

- `ca`, the Kubernetes CA, issues the certificates of the API server and the control plane's
  components, the agent's own client certificate, the kubelets' client certificates, and admin
  kubeconfigs.
- `frontProxyCA` issues the certificate the API server presents to aggregated API servers.
- `etcdCA` issues etcd's server and peer certificates and those of its clients.
- `kubeletServingCA` issues the kubelets' serving certificates. The API server alone trusts it,
  when it connects to a kubelet.
- `serviceAccountKey` signs service-account tokens, with ECDSA on P-256.
- `encryptionKey` is the key with which the API server encrypts Secrets in etcd, with secretbox,
  under a name of the form `chalkos-<time>`.

The CAs live ten years and the keys have no expiry. The CAs that grant different access must not
share a key, and a node refuses materials whose CAs do. An etcd CA that was also the Kubernetes CA
would give every certificate the Kubernetes CA issues full access to etcd. A kubelet serving CA
that was also the Kubernetes CA would let a kubelet's serving certificate pass as the API server's.

Kubeconfigs, the `kube-root-ca.crt` ConfigMap that pods read, and every other client of the API
server trust the Kubernetes CA alone. A kubelet serving certificate, even one approved by mistake,
therefore never verifies as the API server for the names it carries.

The diagram shows what each Kubernetes CA issues.

```mermaid
flowchart TD
    kca["Kubernetes CA"] --> cp["control plane: API server, controller-manager, scheduler, the agent"]
    kca --> kubelet["kubelet client certificates"]
    kca --> admin["admin kubeconfigs"]
    fpca["front-proxy CA"] --> fp["front-proxy client"]
    etcdca["etcd CA"] --> etcd["etcd server, peer and client certificates"]
    ksca["kubelet serving CA"] --> serving["kubelet serving certificates"]
```

## Each node holds the materials of its type

The image's `chalkos.secrets` has two shares: one for the nodes of the descriptor's coordinator
role, which are the control planes, and one for every other node. chalkctl cuts each node's
materials from the secrets file by its role, as
[Declare managed materials](https://chalkos.dev/build/materials/#declare-managed-materials)
describes for any image, and delivers them with `chalkctl config apply`.

| Material | Type | A control plane holds | A worker holds |
| --- | --- | --- | --- |
| `ca` | `x509-ca` | the Kubernetes CA's certificate and key | the certificate |
| `frontProxyCA` | `x509-ca` | the certificate and key | nothing |
| `etcdCA` | `x509-ca` | the certificate and key | nothing |
| `kubeletServingCA` | `x509-ca` | the certificate and key | the certificate |
| `serviceAccountKey` | `signing-key` | the private key | nothing |
| `encryptionKey` | `named-symmetric-key` | the key and its name | nothing |
| `nodeIssuer` | `x509-ca` | the node issuer's certificate and key | nothing |
| `kubeletClient` | leaf of `ca` | nothing | its kubelet client certificate and key |

chalkd keeps the materials on STATE. It grants the Kubernetes materials to `k8s-prepare`,
`k8s-agent` and `k8s-vip`, which read them as systemd credentials, such as
`material_ca.cert.pem` and `material_ca.key.pem`. While a rotation replaces a CA,
`material_ca.accepted.pem` holds the certificates the node still trusts besides, and
`material_ca.cross.pem` the new Kubernetes CA cross-signed by the old one. The node issuer stays
with chalkd, which renews node certificates with it.

A worker holds no CA key, so it issues nothing itself. Nothing on a worker verifies a certificate
with the kubelet serving CA. The worker holds that CA's certificate so that `chalkctl status` lists
its expiry, and its preparation checks that the share holds it without its key.

chalkctl issues the `kubeletClient` leaf from the Kubernetes CA each time it delivers a worker's
materials: common name `system:node:<node>`, organisation `system:nodes`, client use alone, valid
for one year. The worker's status lists it as `leaf kubeletClient`.

## A control plane issues its certificates at every boot

`k8s-prepare` issues these certificates from the CAs among the node's materials at every boot:

| Certificate | Issued from |
| --- | --- |
| the API server's serving certificate, which names the cluster endpoint's name and addresses, every VIP, the node's name and addresses, the `kubernetes` service's names and address, and the loopback addresses | the Kubernetes CA |
| the API server's client of the kubelets, `apiserver-kubelet-client` | the Kubernetes CA |
| the API server's client of etcd, `apiserver-etcd-client` | the etcd CA |
| the front-proxy client | the front-proxy CA |
| etcd's server and peer certificates, which name the node's name and addresses | the etcd CA |
| the certificates in the kubeconfigs of the controller-manager and the scheduler | the Kubernetes CA |
| its own kubelet's client certificate | the Kubernetes CA |

Each lives one year. They are written to `/run/k8s/pki`, on the tmpfs of `/run`, which the static
pods mount as `/etc/kubernetes/pki`, so they never reach a disk.

The agent renews the whole set once two thirds of the lifetime of the one that expires first have
passed, and replaces the directory in one step. The previous set stays in `/run/k8s/pki.old`,
because running containers keep the directory they mounted. Each static pod carries a hash of the
certificates it mounts in the annotation `chalkos.dev/certificates`. A renewal changes the hash, so
the kubelet starts each pod again on the new files. A lock keeps the renewal and a running
preparation from writing the directory at the same time.

The restart takes the node's etcd member down for a moment. Before it, while the renewal holds the
lock on the certificates, it makes the same check as the rollout's `etcd-quorum` gate, that the
other voters keep a healthy quorum without this member. Then it takes etcd's restart reservation,
the key `/chalkos/k8s/etcd-restart`, for five minutes, which leaves the kubelet time to notice the
changed manifests and stop the member. A rollout's reboot of a control plane takes the same
reservation for its drain and reboot, as [Upgrades](upgrades.md#one-etcd-member-restarts-at-a-time)
describes, so one reservation keeps renewals and reboots apart. While a node holds it,
other control planes hold their renewals and reboots, and the gate counts the holder's member as
unhealthy. A renewal tried again while its node holds the reservation renews it for another five
minutes, and never shortens a longer reservation the node holds for its reboot. Once the renewal
wrote the certificates and the static pods, and not before, the agent checks once a minute whether
the restart is over: its etcd member serves the certificate the renewal wrote and is a healthy
voter. Then it deletes the reservation, as long as it is still on the lease the renewal took, which
leaves a reservation that a reboot took in the node's name since alone. It also deletes the
renewal's mark, which keeps a reboot's completion from releasing the reservation while the restart
may still be ahead. A renewal's reservation thus lasts about a minute or two, and five minutes when
the agent cannot release it. When the reservation cannot be read, both the renewal and the gate
wait. A renewal that has to wait is tried again with the agent's usual backoff, from one minute up
to an hour, and chalkd logs:

```text
Kubernetes control-plane certificates: renewal failing: waiting for etcd's quorum: without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs; expires 2027-11-02T09:14:05Z; trying again in 1m0s
```

A cluster with fewer than three voters loses its quorum with any member, so it neither waits for
one nor reserves the restart. Neither does a node whose own member does not answer at all, as
right after a boot. A member that answers but cannot list the members, as without a quorum, makes
the renewal wait.

`k8s-prepare` also runs again when a delivery changes the node's cluster output or its materials.
It then keeps the set in `/run/k8s/pki` while all of it still fits. Each certificate must be valid,
hold the names it would get now and come from the CA that issues now. The CAs, the service-account
keys and the encryption configuration beside them must be those of the materials. The hashes then
stay the same, and the kubelet restarts only a pod whose own manifest changed, such as the
scheduler's for a flag of the scheduler. Only the kubelet's client certificate, which no static pod
mounts, is issued each time.

If one file no longer fits, `k8s-prepare` issues the whole set again, and all four static pods
restart. That happens after a change of the cluster endpoint, the VIPs or the node's addresses that
changes a name or an address in the certificates, and in the accept, the switch and the finish of a
rotation of `cas`, `serviceAccountKey` or `encryptionKey`. A new VIP that is also one of the
endpoint's addresses changes nothing there. A rotation of the cluster CA or the node issuer leaves
the set alone, because no file in it comes from them. The journal of `k8s-prepare.service` names the
first file that did not fit:

```text
issuing the control plane's certificates again: apiserver.crt: the names it is issued for changed
```

The set is replaced as a whole because a pod that kept running would stay on the directory it
mounted, which the next replacement removes. A set that is due for renewal but still valid stays,
because the agent renews it at a time of its own. A delivery that may restart etcd, for new
certificates, a flag or an image, reserves etcd's restart like the agent's renewal does.
`chalkctl config apply` changes one control plane at a time and checks the cluster's health before
the next.

A preparation that fails removes the set. The next one that succeeds issues it again, and all four
static pods restart, even if the config is back to what it was.

The agent's own clients of the API server and of etcd are certificates it issues itself in memory,
from the Kubernetes CA and the etcd CA, valid for one hour and replaced at half their lifetime. The
API server client, `chalkos:chalkd`, is in `system:masters`, because the agent creates the RBAC
bindings everything else depends on.

## Node certificates renew within the cluster

The node certificate is chalkos's own, which chalkd presents and which the cluster registry serves.
The control planes hold the cluster's node issuer, so chalkd on a control plane renews its node's
certificate itself. A worker's chalkd renews through the chalkd of a control plane: the image names
the API's `Endpoint` and its port `chalkd` in `chalkos.nodeCertificate.renewVia`, and the control
plane there signs the renewal with the node issuer it holds. `chalkctl node renew` renews a node
from the secrets file:

```text
$ chalkctl node renew w1
w1 serves a new node certificate; it expires 2027-12-07T14:58:19Z
```

[Who renews a node certificate](https://chalkos.dev/how-it-works/node/certificates/#who-renews-a-node-certificate)
describes the mechanism for any flavor.

## Kubelets renew their own certificates

A kubelet authenticates with a client certificate for `system:node:<node>` in the group
`system:nodes`. A worker receives the first one as its `kubeletClient` material, and its kubelet
registers at the cluster endpoint with it. A control plane issues its own at every boot. The
kubelet renews the certificate itself, once 70 to 90% of its lifetime have passed, through a
certificate signing request. The controller-manager approves such a request for a node that renews
its own, through the RBAC binding the agent applies for it. At each preparation, `k8s-prepare`
keeps a certificate the kubelet renewed when it is valid, issued for the node, and expires later
than the delivered one.

Every kubelet also requests a serving certificate, which the API server checks when it fetches
logs or runs `kubectl exec`. The controller-manager signs it with the kubelet serving CA, and the
API server verifies it against that CA alone. The agent on the control planes approves such a
request when all of these hold:

- the node asks for its own name, and its Node object exists;
- the certificate is for server use only, and names no email address or URI;
- its addresses are ones the node's Node object lists as internal or external IPs;
- its DNS names are the node's name or the host name its Node object lists.

A kubelet writes its Node object's addresses itself, so the agent also refuses a request that
names an address or a name standing for the cluster or for another node:

- an address in the cluster's pod or service ranges;
- a VIP of the cluster;
- the cluster endpoint's host name, and its addresses when the cluster has a VIP. An endpoint
  address is allowed when the cluster has no VIP: it is then the address of a control plane, whose
  own certificate holds it;
- the cluster domain and every name below it, every name below `.svc`, and `kubernetes` and the
  names below it, such as `kubernetes.default`;
- an address or a name that another Node object lists;
- any request of a retired name.

The check proves that no other node and no cluster service claims the address. It does not prove
that the node owns the address: a node can still claim an unused address of its network.

The agent leaves every other request pending and logs why once. It looks at the requests about
every 10 seconds, from the moment the API server is ready, beside the apply of the add-ons. Both
kubelet certificates live in `/var/lib/kubelet/pki` on VAR.

A worker that lost VAR falls back to the kubelet client certificate of its materials, which may
have expired since they were delivered. `chalkctl config apply <node> --materials` delivers the
node's materials again, with a new kubelet client certificate, as
[Deliver a node's materials](https://chalkos.dev/operate/change-config/#deliver-a-nodes-materials)
describes.

## Admin kubeconfigs carry the group chalkos:cluster-admins

The operation `chalkctl k8s kubeconfig` writes an admin kubeconfig for the cluster endpoint.
chalkctl issues its client certificate itself from the Kubernetes CA in the secrets file, in the
group `chalkos:cluster-admins`, which the agent's RBAC add-on binds to `cluster-admin`. The
certificate names the user `--user`, `admin` by default, and is valid for `--validity`, 8 hours by
default. chalkctl writes the file with mode 0600:

```text
$ chalkctl k8s kubeconfig --cluster lab --user e2e --validity 1h
issue   credential from lab/ca, CN=e2e O=chalkos:cluster-admins, 1h OK  sha256:3cb375f381ff… (credential, redacted)
render  kubeconfig                                          OK
```

The group is used instead of `system:masters` because RBAC can take a group's access away, which
it cannot do for `system:masters`. The kubeconfig trusts every certificate the nodes accept for the
Kubernetes CA. The operation declares that its output derives from the material `ca`, so chalkctl
records a kubeconfig it writes to a file, and a rotation of the CAs waits for it to be written
again. [Get kubeconfigs](../k8s/kubeconfig.md) shows how to write and refresh them.

## A rotation replaces the Kubernetes CAs and keys

`chalkctl rotate <cluster>/<target>` rotates three Kubernetes targets in the same four phases as
the cluster CA, accept, switch, refresh and finish, which
[A rotation replaces a CA in four phases](https://chalkos.dev/how-it-works/node/certificates/#a-rotation-replaces-a-ca-in-four-phases)
explains. The descriptor's `rotations` say what each phase does beyond delivering the materials:
the control planes take each phase one at a time, and each counts once its hook
`components-current` finds its Node Ready and its control-plane pods running on the phase's files.
The workers get their materials after them.

- `cas` replaces the four CAs together. In the last control plane's turn of the accept, the switch
  and the finish, the add-ons' workloads restart once `kube-root-ca.crt` holds that node's CAs,
  since their pods read the CAs at start. Only the leading controller-manager publishes
  `kube-root-ca.crt`, and by the last turn every control plane runs on the phase's CAs, whichever
  one leads. That control plane's `components-current` also waits until every add-on workload was
  restarted with the CAs of the phase and none of their pods from before the restart runs. It does
  not wait for the pods of workloads that replace them only when they are deleted, such as a
  DaemonSet with the update strategy `OnDelete`. `restart-addons` names these workloads. If the
  restart fails, the control plane's turn runs again.
  Once every node applied the refresh, every kubelet, the workers' included, removes its serving
  certificate and requests a new one, which the new kubelet serving CA signs.
- `serviceAccountKey` replaces the key that signs service-account tokens. Once every control plane
  applied the refresh, the add-ons' workloads restart, so their pods get tokens of the new key. The
  refresh ends once none of their pods from before the restart runs, with the same exception.
- `encryptionKey` replaces the key that encrypts Secrets in etcd. Once every control plane applied
  the refresh, the encrypted objects are rewritten under the new key.

No rotation pauses. `chalkctl rotate` runs the phases through the refresh, and the finish waits for
the rotation's guards. A guard is a wait: the time a `finishAfter` gives, a read hook that answers
OK once its condition holds, or the outputs chalkctl recorded that derive from the rotated
material. A hook guard that answers RETRY holds until the cluster gets there on its own, and one
that answers DENIED until someone acts. While a guard holds, chalkctl prints it and exits;
`--resume` continues, and `--finish-now` passes every guard that does not keep data readable.

| Rotation | Guard | Holds while |
| --- | --- | --- |
| `cas` | `outputs` | a kubeconfig that `chalkctl k8s kubeconfig` wrote to a file was issued by the old Kubernetes CA |
| `cas` | `podsTrustCA`, hook `pods-trust-ca` | a running pod that mounts `kube-root-ca.crt` started before every node had applied the accept, so it may have read the old CA alone; DENIED `NEEDS_RESTART` with the pods |
| `serviceAccountKey` | `finishAfter` | `serviceAccount.maxTokenExpirationSeconds` of the `Cluster` document, one hour by default, has not passed since the switch |
| `serviceAccountKey` | `tokensCurrent`, hook `tokens-current` | a pod that started before the switch may hold a projected token of the old key, RETRY until its kubelet renews it; or a Secret of type `kubernetes.io/service-account-token` created before the switch holds one, DENIED `RECREATE` |
| `encryptionKey` | `encryptedCurrent`, hook `encrypted-current` | etcd holds an object encrypted with the old key; RETRY, which rewrites the objects again; `--finish-now` does not pass it |

The API server caps every token at the cluster's lifetime and runs with
`--service-account-extend-token-expiration=false`, so every token the old key signed has expired
once `finishAfter` passes, and the kubelets, which renew a projected token once it is older than
80% of its lifetime, have replaced the tokens of running pods. `tokensCurrent` names what
`finishAfter` cannot see: the token Secrets nothing signs again.

The `cas` rotation cross-signs the new Kubernetes CA with the old one when it begins, as
`crossSign` in the CA's declaration asks. The control planes hold the cross certificate until the
finish. From the switch on, the API server's certificate is the new CA's, and the API server serves
the cross certificate after it. A kubeconfig or a pod that trusts the old CA alone verifies the
chain through the cross certificate, so neither loses the API server at the switch; they need
refreshing or restarting before the finish, which the guards wait for. A Kubernetes CA made with
`crossSign` has a path length of one, so a cross certificate fits below it; a CA made before has
none, and its next rotation goes without a cross certificate.

A kubeconfig holds the CA certificates it verifies the API server with, and a rotation cannot reach
it. A kubeconfig written again after the accept trusts both CAs and keeps working after the finish.
It still trusts the old CA then, so whoever holds the old CA's key could pose as the API server to
it until it is written once more, which chalkctl lists after the finish.

Rotating `cas` is also how a leaked kubeconfig is revoked, and it retires every other kubeconfig of
the old CA. The default validity of 8 hours limits how long a leak matters.
[Rotate the Kubernetes CAs and keys](../k8s/rotate-kubernetes-cas.md) gives the steps.

## Revocation reaches Kubernetes through retired names

The revocation lists are chalkos's: chalkd on every node enforces them, as
[Revocation lists refuse certificates by name](https://chalkos.dev/how-it-works/node/trust/#revocation-lists-refuse-certificates-by-name)
describes. The Kubernetes API server reads neither list: it accepts a kubelet client certificate of
the Kubernetes CA until the certificate expires. The flavor therefore takes part in a revocation
only for a retired name, through the descriptor's `revoke` phase. A cutoff needs nothing from
Kubernetes, so the phase skips its action for one.

### A cutoff leaves the kubelet's client certificates valid

A cutoff refuses the node's old node certificate on every chalkd, so the old machine renews
nothing through a control plane. Its kubelet client certificate is signed by the Kubernetes CA,
and the API server accepts it until it expires. The name
stays usable, so a node reinstalled under it gets a new kubelet client certificate and registers
its Node again. A cutoff therefore fits a machine that is reinstalled. A rotation of the cluster's
`cas` ends the old kubelet client certificates, but not one a kubelet renewed through the API
server's certificate signing requests while the old CA still verified, which a node may do for its
own name. A machine that may be compromised therefore leaves under a retired name.

### A retired name's kubelet can write nothing

`chalkctl node remove`, and `chalkctl node revoke --retire`, retire a name. The descriptor's
`revoke` phase then runs the hook `revoke` on the first control plane that answers. It never asks
the node of that name, because a control plane that was just removed has stopped its API server. The
agent adds the name to the ConfigMap `kube-system/chalkos-revoked-nodes`, applies the API server's
admission policy again and deletes the name's Node. The removal of a worker in the end-to-end tests
prints this:

```text
$ chalkctl node remove w1
k8s (lab): remove drain on cp1: OK "cordoned, evicted 0 pods, kept 4"
retired: w1 (cluster lab). The name can never be issued again.
trust generation 1 → 2
k8s (lab): revoke revoke on cp1: OK "w1 added to the admission-policy list; its Node deleted"
pushed to 2 of 2 nodes
```

The list takes effect in two places:

- The ValidatingAdmissionPolicy `chalkos-revoked-nodes` denies every create, update, delete and
  connect by the user `system:node:<name>` of a retired name, on subresources too, with the message
  `node w1 is retired`. The kubelet can neither register its Node again nor request a new
  certificate.
- The agent's approver leaves the name's kubelet serving certificate requests pending.

A control plane lists the retired names in its status:

```text
retired names: w1
```

The policy takes no parameters. The agent writes the retired names into the policy's CEL
expression itself, and the policy fails closed. Every control plane compares the ConfigMap's
resource version with the one it last applied the policy from, about every 10 seconds, and applies
the policy again when they differ or its last apply failed. So the policy follows a ConfigMap
edited by hand within about 10 seconds.

A hook that fails, because no other control plane answers or its API server is down, leaves the
revocation pending in the secrets file, and the cluster's next command runs it again first. In the
meantime chalkd refuses the retired name on every node that has received the new lists, since that
part needs no control plane.

Retired names are never dropped, so the list only grows. The API server compiles no expression
longer than 100,000 characters, so a control plane refuses a name that would make the policy's
list longer than 90,000, with the reason `REVOKED_LIST_FULL`. `chalkctl status` marks the line as a
problem once the list is more than 80% full, as in `retired names: w1, …; the list is 83% full`.

### A retired name's reads and certificates stay valid

Retiring a name shuts out the kubelet's writes and the node's renewals. Beside the gaps that
[A node's access ends with its certificate](https://chalkos.dev/how-it-works/node/security/#a-nodes-access-ends-with-its-certificate)
lists for every node, it leaves these:

- The API server's admission sees writes alone. The kubelet can still read what every kubelet
  may: Services, Endpoints and EndpointSlices, and a few cluster-scoped kinds such as Nodes and
  RuntimeClasses. The Secrets and ConfigMaps of the pods bound to the node stay readable until the
  pod garbage collector deletes those pods, shortly after their Node is gone.
- A control plane's disk holds the Kubernetes CA's key beside the node issuer's. Rotating the
  cluster CA, the cluster's node issuer and its `cas` cuts off a former control plane, or a stolen
  copy of its disk. Its etcd and front-proxy certificates, and any kubelet serving certificate it
  signs with the kubelet serving CA's key, stay valid until the `cas` rotation has finished.
- A cluster-admin can edit or delete the ConfigMap and the policy with kubectl. The policy follows
  the ConfigMap within about 10 seconds. An edited or deleted policy stays so until the ConfigMap
  changes or the agent restarts. The secrets file's list stays the authority for chalkd, and
  `chalkctl node revoke <name> --retire` adds a missing name again.

## The cluster registry checks each request against the node's trust

The [cluster registry](overview.md#the-cluster-registry-serves-images-from-the-control-planes)
serves HTTPS, TLS 1.3 at least, with the node's node certificate, which names the node's static
addresses. Its endpoints are such addresses, so containerd and chalkctl verify an endpoint by the
cluster CA, as they verify chalkd.

`chalkos-k8s-registry` runs as a user of its own, which cannot read STATE. chalkd grants its unit
the node's certificate and key as credentials, and restarts the unit when it renews the node
certificate. The registry reads the node's public trust, the cluster CAs and the revocation and
retired lists in `/run/chalkos/node`, again at every request, so it follows a rotation of the
cluster CA or a revocation without a restart. containerd passes over an endpoint that restarts to
the next one.

The registry asks a client for its certificate during the handshake and checks it per request:

- A pull, any GET or HEAD request, the catalog included, needs a certificate of the cluster CA: a
  node's or a client file's of any role. containerd presents the node certificate, which
  `k8s-registry-mirrors` writes for it, and reads the file again for every pull. The registry drops
  an `Authorization` header from a read, so the credentials containerd sends along mean nothing
  there.
- Every other request needs a client certificate of the admin role: a push, a delete, and garbage
  collection through `POST /chalkos/v1/gc`. A certificate the node issuer issued is a node's,
  whatever its Organization, so no node writes.

A request without a certificate, or with one that does not verify against the cluster CAs at the
time of the request, such as one that expired on a kept connection, gets 401, and the registry
closes the connection. One that the revocation list or the retired names refuse gets 403, and so
does a write with a certificate of another role. The message of a refused read starts with `reading
the registry needs a certificate of the cluster CA, a node's or a client file's, or of a reader CA`,
that of a refused write with `writing to the registry needs a client certificate of the admin role`.
The registry also serves reads to certificates of the `ClusterRegistry`'s `readerCAs`, the CAs of
other clusters. Such a certificate never writes, and the node's lists do not apply to it.

An admin pushes images over TLS with an admin client file, as `chalkbuild copy` does, which [Push
the images](../k8s/cluster-registry.md#push-the-images) shows. The operations `chalkctl k8s
registry-list`, `registry-delete` and `registry-gc` do not reach the registry's port: their hooks
ask the registry's socket on each node, and chalkd checks the role each hook declares:
`registry-list` needs the reader role, `registry-delete` and `registry-gc` the admin role.

## Limits

- Nothing revokes a single kubeconfig. It works until its certificate expires or the Kubernetes CA
  is rotated.
- The approver of kubelet serving certificates checks a request against the addresses the Node
  object lists. A kubelet reports those addresses itself. The approver refuses the cluster's
  addresses and names and those of the other nodes, but a node can still claim an unused address
  of its network. Only the API server trusts such a certificate, when it connects to a kubelet.
- A control plane holds every Kubernetes CA key. Taking one over gives full access to the
  cluster's Kubernetes.
- A cutoff leaves a node's kubelet client certificates valid at the API server until they expire.

## Related pages

- [Certificates](https://chalkos.dev/how-it-works/node/certificates/): the cluster CA, the node issuer and
  how a rotation runs.
- [The control plane](control-plane.md): the static pods that run on these certificates.
- [Security model](https://chalkos.dev/how-it-works/node/security/): what a node's certificates
  grant and how its access ends.
- [Add and remove nodes](https://chalkos.dev/operate/add-remove-nodes/): removing a node, revoking
  its certificates and retiring its name.
- [Rotate the Kubernetes CAs and keys](../k8s/rotate-kubernetes-cas.md).
- [Operations](../reference/operations.md) for `chalkctl k8s kubeconfig`.
