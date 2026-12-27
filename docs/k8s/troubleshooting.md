---
title: "Troubleshoot Kubernetes"
description: "Find out from a node's Kubernetes status why it does not prepare, join, serve logs, reach other pods or register, and what each state means"
---

# Troubleshoot Kubernetes

This page is for an operator whose cluster misbehaves on chalkos-k8s nodes. Each section starts
from a symptom, names the likely cause and the fix. Most symptoms show in the node's Kubernetes
section of `chalkctl status`, the others in kubectl. chalkos's
[Troubleshooting](https://chalkos.dev/operate/troubleshooting/) covers the node itself: its boot,
disks, upgrades and node certificates.

## Before you begin

You need the secrets file or a reader client file for `chalkctl status` and `chalkctl logs`, and a
kubeconfig for kubectl, which [Get kubeconfigs](kubeconfig.md) writes.

Run `chalkctl status` on the node first. The k8s flavor's status hook adds the node's Kubernetes
section, as on the e2e test's control plane:

```text
kubernetes: control plane, bootstrapped
node ready: True
versions: API server 1.37.3, kubelet 1.37.3, control-plane pods current
control plane: current
etcd: voter, leader, cluster 8138989705488bf0
```

The first line names the node's type, `control plane` or `worker`, and its state. A problem in any
line counts in the summary at the top of the status, such as `cp1: 1 problem: 1 pods not running`,
and pods bound to the node that do not run follow as a table:

```text
1 pods not running:
  POD                                  PHASE    REASON
  kube-system/coredns-b7f76f6cd-8pz79  Pending  ContainerCreating
```

## What each state means

| State | Meaning |
| --- | --- |
| `no cluster: the node's config gives none for this image` | The node's config holds no `Cluster` document. |
| `no materials` | The node holds no Kubernetes materials yet; `chalkctl config apply --cluster <cluster>` gives them, as the bring-up does. |
| `preparing` | `k8s-prepare.service` prepares the node's addresses, certificates and kubelet flags. |
| `preparation failed: <reason>` | The preparation stopped; the sections below cover the reasons. |
| `waiting for the cluster at <endpoint>; bootstrap only the first control plane of a new cluster` | A control plane that holds materials and finds no cluster to join at the endpoint yet. |
| `joining the cluster at <endpoint>: <step>` | A join that runs, with its step or its last error. |
| `bootstrapped` | A control plane that is an etcd voter, by bootstrap or join. |
| `bootstrapped: <problem>` | A control plane whose etcd member belongs to another cluster than the members it reaches. |
| `bootstrapped: recovering etcd: <step>` | A control plane while [`etcd-recover`](../reference/operations.md#etcd-recover) makes it etcd's only member, with the current step. |
| `joined` | A worker. |
| `joined: <problem>` | A worker whose Node lacks a pod range of one of the cluster's families. |
| `left etcd; reinstall the node to join the cluster again` | A control plane after [`etcd-leave`](../reference/operations.md#etcd-leave). |
| `etcd data missing: restore etcd or reinstall the node` | A bootstrapped control plane whose `/var/lib/etcd` is empty, while its markers in `/var/lib/k8s` remain. |

The lines after the state:

| Line | Shows |
| --- | --- |
| `node ready: <status>` | The Node's `Ready` condition, with its reason and message when it is not `True`. |
| `versions: API server <v>, kubelet <v>[, control-plane pods <state>]` | The API server the node's config names and the image's kubelet; on a control plane, `current` once its static pods run the images its config names and are `Ready`. |
| `control plane: <state>` | On a control plane, `current` once its API server and etcd serve the certificates it holds, its API server answers ready and its static pods run on its current files; otherwise what is behind. |
| `vip: holder` or `vip: standby` | On a control plane of a cluster with a VIP, whether it holds it; `vip: unknown: <reason>` when the node cannot read its interfaces' addresses, and then it counts as the holder. |
| `etcd: <role>, cluster <id>` | On a control plane, `voter` or `learner`, `leader` when it leads, and the etcd cluster's ID. |
| `retired names: <names>` | On a control plane, the retired names its admission policy refuses. |
| `source address: ...` | On a control plane, the other etcd members it reaches from an address its certificates lack, as [A control plane never becomes an etcd voter](#a-control-plane-never-becomes-an-etcd-voter) describes. |
| `bgp: ...` | On a node with BGP, its sessions, as [Announce addresses with BGP](bgp.md) describes. |

When `k8s-agent.service` does not answer, the section is one line,
`kubernetes: unknown: the agent does not answer: <error>`; `chalkctl logs <node> --unit
k8s-agent.service` shows why.

## The node has no address

The Kubernetes line reads:

```text
kubernetes: worker, preparation failed: no ipv4 node address matches <selector> (the node has <addresses>), 5m0s after chalkos-node-addresses.target
```

`<selector>` names what the node looked for: `validSubnets` with the subnets, `nodeIP` with a
fixed address, `the pinned address` of a control plane, or `the default filter`. `<addresses>`
lists the node's addresses of that family, each with its interface. The line names `ipv6` when the
IPv6 address is missing. The node waited `spec.nodeIP.timeout` of the `Cluster` document, 300
seconds by default, for an address that matches `nodeIP.addresses` or `nodeIP.validSubnets` of its
`Node` document, or the cluster's `nodeIP.validSubnets`. It found none, so it runs neither the
kubelet nor static pods.

Check the node's `Network` documents and its DHCP lease, and that the subnets include the network
the node is on. [Configure the cluster](configure.md) shows `nodeIP`. Deliver the corrected
documents, or reboot the node once the network is right:

```sh
chalkctl config apply w1 --secrets=lab.json
```

Three other preparation failures name the addresses:

- `flannel needs the node's IPv4 and IPv6 addresses on one interface; ...` appears on a dual-stack
  node whose two addresses sit on different interfaces. Move both onto one interface in the
  `Network` documents.
- `the node's address <address> is outside vxlanSourceSubnets <ranges>, from which alone the other
  nodes take VXLAN` appears when the node's address lies outside the `Flannel` document's ranges,
  as [Pods on different nodes cannot reach each other](#pods-on-different-nodes-cannot-reach-each-other)
  describes.
- `pinned address <address> is not present` appears on a control plane that booted without an
  address it was pinned to when it joined etcd.
  [A control plane lost its pinned address](ha-control-plane.md#a-control-plane-lost-its-pinned-address)
  covers the fix.

## A control plane waits for the cluster

The Kubernetes line reads:

```text
kubernetes: control plane, waiting for the cluster at https://10.0.0.11:6443; bootstrap only the first control plane of a new cluster
```

A control plane that holds its materials reads this until it finds an API server of its cluster at
the endpoint. Run `chalkctl config apply --cluster <cluster>`: it bootstraps the first control
plane by name of a cluster the secrets file does not record as initialized, and gives the other
nodes their materials one wave at a time, as [Bring up a cluster](bootstrap.md) describes.

When the cluster is bootstrapped already, the line means the node finds no API server of its
cluster at the endpoint. Check that:

- the VIP is held, when the endpoint is a VIP: another control plane's status shows `vip: holder`;
- the node reaches port 6443 at the endpoint's address, through any load balancer in between.

`chalkctl logs <node> --unit k8s-agent.service` shows the join's errors. [Plan a cluster](plan.md)
lists what the endpoint must reach.

## A control plane does not finish joining

A joining control plane names its current step, or its last error, after
`joining the cluster at <endpoint>:`. Two states point to a cause:

- `etcd member <id> catches up` for a long time: the node cannot reach the other members on port
  2380, or its etcd is still copying a large database. The join gives up after ten minutes with
  `etcd member <id> did not catch up with the leader within 10m0s` and tries again. Check the
  network between the control planes.
- `etcd has a member cp3 already; remove it with chalkctl k8s etcd-remove-member --member cp3`: a
  member is left over from an earlier install of the node. Run the command the line names. The
  node tries again every 10 seconds and joins.

[A control plane cannot rejoin etcd](ha-control-plane.md#a-control-plane-cannot-rejoin-etcd) lists
every state that holds a control plane back, with its fix.

## A control plane never becomes an etcd voter

A joining control plane stays at `etcd member <id> catches up`, or its etcd does not start, and
the join gives up after ten minutes and tries again. The other members' etcd logs
`rejected connection on peer endpoint` with the joining node's address as `remote-addr` and an
error such as `tls: "192.168.1.50" does not match any of DNSNames ["localhost" "cp3"]`. When the
other side answers that address by another path, as through a router's stateful firewall, the
joining node's kubelet also logs `TLS handshake timeout` against the API server at the VIP.

The node reaches the other control planes from an address its etcd certificate does not name, such
as a DHCP lease, a SLAAC address or an IPv6 temporary address, and etcd refuses such a peer. The
node's status names each peer, the source the kernel picks and the node's address:

```text
source address: reaches etcd peers from an address its certificates lack, which etcd refuses; see https://k8s.chalkos.dev/how-it-works/networking/#nodes-connect-from-their-node-address
  PEER  ADDRESS       SOURCE        NODE ADDRESS
  cp2   192.168.1.12  192.168.1.50  192.168.1.11
```

The same line on a bootstrapped control plane means that it reaches the joining node from such an
address. etcd still accepts a source that DNS ties to the node's name, so check the other members'
etcd logs for the rejection before you treat the line as the cause.
`chalkctl node diag <node> route-get address=<peer address>` shows the route and its source as
`prefsrc`. Fix the routes in the node's `Network` documents, as
[Nodes connect from their node address](../how-it-works/networking.md#nodes-connect-from-their-node-address)
shows for each setup. BGP sets the source of its routes itself.

A bootstrapped control plane takes the fixed documents with `chalkctl config apply`, and the join
tries again on its own. The joining node refuses every delivery while its etcd member is a
learner, because a restart of its agent could leave the learner behind; `chalkctl config apply`
gives up after two minutes with `the node is joining the cluster's etcd`. Take the joining node out
of etcd, which removes its learner, then reinstall it with the fixed documents in its config:

```sh
chalkctl k8s etcd-leave --node cp3
```

## The API server is down because most control planes are lost

kubectl gets no answer at the cluster's endpoint, and no control plane shows `vip: holder`. Of three
control planes, two do not answer `chalkctl status` either. etcd has lost its quorum, the majority
of its voters, and without it no API server is ready. Pods that already run keep running. On the
control plane that is left, `node ready:` reads `unknown: <error>`, and so does `etcd:` once that
node has restarted.

Bring one of the two back if its disk is intact, for example by repairing its power or network. etcd
then has a quorum again without further steps. A reboot of the control plane that is left does not
help.

If both are lost for good, power them off and recover etcd from the one left:

```sh
chalkctl k8s etcd-recover --node cp1 --lost cp2,cp3 --secrets=lab.json
```

Read [Recover from the last control plane](ha-control-plane.md#recover-from-the-last-control-plane)
first. It says what the recovery loses and why a machine that is only unreachable must not be named
as lost. [`etcd-recover`](../reference/operations.md#etcd-recover) lists the reasons for a refusal.
Do not set `force-new-cluster` in etcd's `extraArgs` instead: it would remove the control planes
that join later each time etcd restarts, and `etcd-recover` refuses while it is set.

A delivery to the node during the recovery waits with `the node is recovering etcd: <step>`. Apply
it again once the recovery has ended.

## kubectl logs and exec fail on a node

`kubectl logs`, `kubectl exec` and `kubectl port-forward` fail for pods on one node, with a TLS
error from that node's kubelet, while other commands work. The API server checks the kubelet's
serving certificate when it connects, and that node has none yet: its request for one is pending,
as the next section describes.

## Kubelet certificate requests stay pending

Each kubelet requests a serving certificate through a CertificateSigningRequest of signer
`kubernetes.io/kubelet-serving`. `k8s-agent.service` on every bootstrapped control plane approves a
request that meets these conditions:

- The node asks for its own name, and its name is not retired.
- The request is for server use: digital signature, key encipherment and server authentication
  alone.
- It names only addresses that the node's Node reports, and as DNS names only the node's name and
  host name.
- It names no address or name of the cluster, such as the VIP, the endpoint, an address of the pod
  or service ranges, or a name below the cluster domain, and none that another Node reports.

The agent leaves every other request pending. List the requests:

```sh
kubectl get csr
```

A request whose condition stays `Pending` was refused. The agent's journal on a control plane
names the reason once per request:

```sh
chalkctl logs cp1 --unit k8s-agent.service
```

The line reads `leaving certificate request <name> pending: <reason>`. The most common reasons:

- `node w1 does not report the address <address>`: the kubelet asks for an address the Node
  lacks. Compare `kubectl get node w1 -o wide` with the node's `Network` and `Node` documents.
- `node w1 has no Node object`: the kubelet has not registered its Node yet.
- `node w1 is retired`: the node's name is retired, as
  [A node's writes are denied as retired](#a-nodes-writes-are-denied-as-retired) describes.

The agent looks at the pending requests every 10 seconds and checks each one again, so it approves
a request once the Node reports what the request asks for. It approves no client certificate
requests: the controller-manager approves those when a kubelet renews its own client certificate.
[Certificates](../how-it-works/certificates.md) explains both certificates.

## Pods on different nodes cannot reach each other

Pod traffic between nodes travels in flannel's VXLAN, on UDP port 8472. Three causes stop it:

- A node whose address lies outside `vxlanSourceSubnets` of the `Flannel` document refuses to
  prepare, because the other nodes would drop its VXLAN; its line reads
  `preparation failed: the node's address <address> is outside vxlanSourceSubnets ...`. Widen the
  ranges in the `Flannel` document and deliver it to every node. chalkctl refuses cluster files
  whose nodes hold different `Flannel` specs.
- Small packets pass and large ones hang, as with TLS handshakes or large responses: the VXLAN MTU
  is too large for the network. flannel gives its VXLAN devices the MTU minus 50, and the kernel
  limits them to the interface's MTU minus 50 for IPv4 and 70 for IPv6. Set `spec.mtu` of the
  `Flannel` document to the network's MTU, minus 20 when IPv6 carries the VXLAN.
- A firewall between the nodes drops UDP port 8472.

[Configure the cluster](configure.md) shows the `Flannel` document.

## A Node has no pod range

A worker's Kubernetes line reads:

```text
kubernetes: worker, joined: the Node has no ipv6 pod range; the control plane allocates ranges of the families the cluster was created with
```

The controller-manager allocates pod ranges of the families the control planes run with, and this
worker's `Cluster` document names a family the cluster was not created with. That happens when a
new worker is installed after `ipFamilies` changed in the cluster files: running nodes refuse the
change, but a new node has no running config to compare with. Restore the original `ipFamilies`,
deliver the config and reinstall the worker. [Plan a cluster](plan.md) explains why the families
are fixed.

## A control plane refuses the cluster's families

A control plane's Kubernetes line reads:

```text
kubernetes: control plane, preparation failed: the cluster was created with families [ipv4]; ipFamilies is [ipv4 ipv6]; changing the families of a running cluster is not supported
```

When a control plane joins etcd, it pins an address of each family the cluster was created with,
the primary one first. At every boot it compares them with `ipFamilies` of its `Cluster` document.
This node's document lists other families, or the same ones in another order, so it runs neither
etcd nor the kubelet.

Set `ipFamilies` back to the families after `created with`, in that order, and deliver the config
with `chalkctl config apply cp1 --secrets=lab.json`. A node whose running config holds the
changed families refuses that change back. Take it out of etcd with
`chalkctl k8s etcd-leave --node cp1 --through-others` and reinstall it, as
[A control plane lost its pinned address](ha-control-plane.md#a-control-plane-lost-its-pinned-address)
describes.

## The kubelet's client certificate was lost with VAR

A worker's kubelet renews its client certificate itself and keeps it on VAR. When VAR lost its
data, `k8s-prepare.service` installs the kubelet client certificate of the node's materials on
STATE instead, the one the worker received with its last delivery of materials. `chalkctl status
w1` lists that one under `certificates:` with its expiry:

```text
leaf kubeletClient         expires 2027-12-07
```

When it expired too, the kubelet cannot reach the API server. Deliver the node's materials again,
with fresh leaf certificates:

```sh
chalkctl config apply w1 --materials --secrets=lab.json
```

chalkctl issues the certificate from the Kubernetes CA in the secrets file.

## A node's writes are denied as retired

The node's Node is gone, and the API server refuses every write of its kubelet, its Node
registration included, through the admission policy `chalkos-revoked-nodes`, whose message reads
`node w1 is retired`.

The name `w1` is retired: [`chalkctl node remove`](https://chalkos.dev/reference/cli/chalkctl_node_remove/)
or `chalkctl node revoke w1 --retire` put it on the secrets file's retired list, and the revoke
phase of the k8s flavor added it to the admission policy and deleted its Node. `chalkctl status`
of a control plane lists it, as in the e2e test after it removed w1:

```text
retired names: w1
```

Every machine of that name is shut out, a node installed afresh included, and nothing takes a
retired name off the list. Give the machine a new name and install it under that name, as
[Add and remove nodes](https://chalkos.dev/operate/add-remove-nodes/) describes.

## A node's calls are refused as revoked

chalkctl refuses to reach a node whose certificate was issued before its name's cutoff, which
`chalkctl node revoke` without `--retire` sets. The node's own calls fail too: its renewals through
a control plane are refused. A cutoff fits a node that is reinstalled under its name: the install
issues a certificate after the cutoff, and the node works again. The k8s flavor needs nothing from
Kubernetes for a cutoff, so the node's Node stays.

- A node revoked by mistake comes back with `chalkctl node unrevoke w1`.
- A node that keeps its disk but should stay revoked takes a new certificate with
  `chalkctl node renew w1 --ignore-revoked`, which moves the cutoff past it.

## A renewal or rollout waits for etcd's restart reservation

A rollout stops at a control plane's `etcd-quorum` gate with a message that names another control
plane as holding etcd's restart reservation:

```text
cp1: beforeReboot gate etcd-quorum on cp2: RETRY 5s "without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs; cp3: it holds etcd's restart reservation"
```

The rollout's action `etcd-restart-reserve` may also answer RETRY with
`waiting for etcd's quorum: cp3 holds etcd's restart reservation` until the run's `--timeout`, and
`chalkctl status` on another control plane may show its renewal failing with that message.

A renewal of a control plane's certificates, a rollout's reboot of a control plane and a delivery
that may restart etcd each take this reservation first, so only one of them restarts an etcd member
at a time. With fewer than three voters none of them takes it. A renewal holds the reservation until
its member is a healthy voter and serves the renewed certificate, or for five minutes at most. If
its node already holds the reservation for a reboot or a delivery, it stays as long as that needs
it. A reboot holds it until the node's member is a healthy voter again, and a delivery until the run
has kept the config. While the member stays down or a learner, or after a delivery that failed, the
reservation stays until its lease expires, 30 minutes after it was taken.
[Upgrades](../how-it-works/upgrades.md#one-etcd-member-restarts-at-a-time) explains it.
`chalkctl k8s etcd-restart-lock` shows who holds it and for how long:

```console
$ chalkctl k8s etcd-restart-lock
etcd-restart-lock etcd-restart-lock on cp1                       OK  cp3 holds etcd's restart reservation since 2026-12-11T09:14:05Z, for 27m13s more at most (lease 694d7b2c1e0a5f13 of 30m0s)
```

Wait for the holder to finish, then run the rollout's command again; a renewal that waits tries
again by itself. When the holder's reboot stopped while the node was down, or the node never came
back, the reservation stays until its lease expires, within the time `etcd-restart-lock` shows.
When the holder is gone for good, or you cannot wait, delete the reservation. Name the holder and
the lease that `etcd-restart-lock` showed:

```console
$ chalkctl k8s etcd-restart-unlock --holder cp3 --lease 694d7b2c1e0a5f13
etcd-restart-unlock etcd-restart-unlock on cp1                   OK  deleted etcd's restart reservation of cp3
```

The operation deletes the reservation only while that holder holds it on that lease. If the lease
expired meanwhile and another control plane reserved a restart, the operation answers DENIED
OTHER_HOLDER, names the new holder and leaves its reservation. It answers the same if the
reservation is for a reboot or a delivery and the holder is also renewing its certificates, for five
minutes at most. If the holder is lost, leave out `--lease` to delete the reservation anyway.

Delete it only when the holder's etcd member is not about to restart. Without the reservation, a
renewal or a reboot of another control plane may restart a second member while the holder's is
down, and with three voters etcd then loses its quorum.

## What next

- [Troubleshooting](https://chalkos.dev/operate/troubleshooting/) covers the node: boot, disks,
  upgrades and node certificates.
- [Status and logs](https://chalkos.dev/operate/status-and-logs/) explains chalkos's lines of
  `chalkctl status` and the units to read.
- [Run a highly available control plane](ha-control-plane.md) covers etcd's members and how to
  bring a control plane back.
- [The control plane](../how-it-works/control-plane.md) explains bootstrap, join and the
  certificates.
