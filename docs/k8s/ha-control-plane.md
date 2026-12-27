---
title: "Run a highly available control plane"
description: "Run three control planes behind a VIP, add, remove or replace one while etcd keeps its quorum, and recover etcd from the last one"
---

# Run a highly available control plane

This page is for an operator who runs a cluster with three control planes behind a VIP, a virtual
IP address that one healthy control plane holds at a time. Three control planes keep the
Kubernetes API and etcd available while one of them reboots or fails. At the end three control
planes are healthy etcd voters, and you know how to add, remove and replace one without losing
etcd's quorum, the majority of voters etcd needs to accept a write. You also know how to recover
etcd when only one control plane is left.

The page follows a cluster `lab` whose control planes `cp1`, `cp2` and `cp3` sit at 192.168.1.11
to 192.168.1.13 on one layer-2 segment, behind the VIP 192.168.1.10.

## Before you begin

- You have a workstation set up as
  [chalkos's workstation guide](https://chalkos.dev/operate/workstation/) describes, with the
  cluster files, the secrets file `lab.json` and an image of the k8s flavor, such as
  `k8s-1-37-metal`.
- You made the decisions of [Plan a cluster](plan.md): three control planes, and a VIP as the
  cluster endpoint.
- The three machines share one layer-2 segment, each with a static address, and one free address
  on the segment is left for the VIP. Control planes on different links announce the VIP over BGP
  instead, as [Announce the VIP over BGP](#announce-the-vip-over-bgp) describes.
- Each machine is booted into the installer, as
  [Install a node](https://chalkos.dev/operate/install/) describes.

## Define three control planes and the VIP

Every node of the cluster gets the `Endpoint` document `api`, which holds the VIP's address and
the API server's port, and the `Cluster` document, which names it as the cluster endpoint in
`spec.endpoint` and as the VIP in `spec.vip`. With no workers, `allowSchedulingOnControlPlanes`
lets workloads run on the control planes:

```yaml title="cluster/cluster.yaml"
apiVersion: chalkos.dev/v1alpha1
kind: Endpoint
metadata: {name: api}
spec:
  addresses: [192.168.1.10]
  ports:
    - {name: apiserver, port: 6443}
---
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  allowSchedulingOnControlPlanes: true
  endpoint: {endpointRef: {name: api, port: apiserver}}
  vip: {endpointRef: {name: api}, mode: l2}
  images:
    apiServer: registry.k8s.io/kube-apiserver:v1.37.3@sha256:<digest>
    controllerManager: registry.k8s.io/kube-controller-manager:v1.37.3@sha256:<digest>
    scheduler: registry.k8s.io/kube-scheduler:v1.37.3@sha256:<digest>
    proxy: registry.k8s.io/kube-proxy:v1.37.3@sha256:<digest>
    etcd: registry.k8s.io/etcd:3.7.0-0@sha256:<digest>
    coredns: registry.k8s.io/coredns/coredns:v1.14.6@sha256:<digest>
    pause: registry.k8s.io/pause:3.10.2@sha256:<digest>
    flannel: ghcr.io/flannel-io/flannel:v0.28.9@sha256:<digest>
---
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Flannel
metadata: {name: default}
spec:
  vxlanSourceSubnets: [192.168.1.0/24]
```

[Configure the cluster](configure.md) covers the images and the `Flannel` document. Each control
plane has a file of its own with its system disk, its static address and `type: controlplane`:

```yaml title="nodes/cp1.yaml"
apiVersion: storage.chalkos.dev/v1alpha1
kind: SystemDisk
metadata: {name: system}
spec:
  disk: {path: /dev/disk/by-id/nvme-<serial>}
---
apiVersion: networkd.chalkos.dev/v1alpha1
kind: Network
metadata: {name: 10-lan}
spec:
  match: {macAddress: "02:00:00:00:00:11"}
  network: {address: [192.168.1.11/24], gateway: 192.168.1.1}
---
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Node
metadata: {name: default}
spec:
  type: controlplane
```

`nodes/cp2.yaml` and `nodes/cp3.yaml` differ in their disk, MAC address and address. The cluster
files name the cluster with the flavor `k8s`, its image and secrets file, and the three nodes at
their addresses:

```yaml title="chalkos.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: lab}
spec:
  flavor: k8s
  images:
    k8s-metal: {source: {directory: images/k8s-1-37-metal}}
  secrets: {file: {path: lab.json}}
  files: [cluster/*.yaml]
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: control-planes}
spec:
  clusterRef: {name: lab}
  imageName: k8s-metal
  machines:
    cp1: {address: 192.168.1.11, files: [nodes/cp1.yaml]}
    cp2: {address: 192.168.1.12, files: [nodes/cp2.yaml]}
    cp3: {address: 192.168.1.13, files: [nodes/cp3.yaml]}
```

The holder adds the VIP to the interface that holds the node's address of the VIP's family; a
`Node` document can name another interface in `spec.vip.interface`. A cluster takes at most one
VIP per family, and the endpoint's first address must be one of the VIPs. Check the files with
`chalkctl validate`.

## Announce the VIP over BGP

The default mode of the VIP, `l2`, needs the control planes on one layer-2 segment. When they sit
on different links, or the nodes announce their addresses to a fabric over BGP, set
`spec.vip.mode` to `routed` in the `Cluster` and name an interface in each control plane's `Node`,
as [Announce the VIP](bgp.md#announce-the-vip) describes. The election stays the same, and the
holder's BGP speaker announces the VIP instead of gratuitous ARP and neighbour advertisements.

## Install the three and bring the cluster up

Install each control plane at the address and with the fingerprint its console shows:

```sh
chalkctl install cp1 --secrets=lab.json --address=<address> --fingerprint=<fingerprint>
chalkctl install cp2 --secrets=lab.json --address=<address> --fingerprint=<fingerprint>
chalkctl install cp3 --secrets=lab.json --address=<address> --fingerprint=<fingerprint>
```

`chalkctl install` gives a node no Kubernetes materials, the cluster's certificates and keys, so
each node waits after its first boot. `chalkctl config apply --cluster lab` brings the cluster up,
as [Bring up a cluster](bootstrap.md) describes:

1. cp1, the first control plane by name, gets its materials and bootstraps etcd. The secrets file
   records the etcd cluster's ID as the cluster's.
2. cp2 and then cp3 get their materials and join, one at a time, because etcd accepts one learner
   at a time. A control plane counts as joined once it is an etcd voter, its Node is `Ready` and
   its control-plane pods run the images its config names.
3. Workers, when the cluster has any, get their materials last, five at a time.

The bring-up of the e2e test's cluster of one control plane and one worker reads:

```text
bootstrap lab on cp1
  materials cp1
  bootstrap on cp1: RETRY "etcd cluster 8138989705488bf0; its Node is not Ready yet: False"
  bootstrap on cp1: RETRY "etcd cluster 8138989705488bf0; its Node is not Ready yet: False"
  bootstrap on cp1: OK "bootstrapped already: etcd cluster 8138989705488bf0"
  store     lab initialized, cluster ID 8138989705488bf0
  materials w1
join w1: joined
```

Once cp1's API server is ready, cp1 holds the VIP. A joining control plane adds itself to etcd as a
learner, a member that receives etcd's data but has no vote. Once its member caught up with the
leader, it has the member promoted to a voter and starts the rest of its control plane. Its
Kubernetes line in `chalkctl status` names the step:

```text
kubernetes: control plane, joining the cluster at https://192.168.1.10:6443: checking etcd's members
kubernetes: control plane, joining the cluster at https://192.168.1.10:6443: etcd member af880a99b80b32b3 catches up
```

Before the node adds itself as a learner, it pins its addresses on VAR. From then on, every boot
waits for exactly these addresses before it starts etcd, as
[A control plane lost its pinned address](#a-control-plane-lost-its-pinned-address) describes.

## Check that the VIP moves

The control planes elect the VIP's holder in etcd, and a control plane campaigns only while its
own API server answers ready. The holder's lease lasts 10 seconds. A holder whose API server fails
three health checks in a row resigns, and a holder that stops answering loses its lease; another
healthy control plane then wins the election and adds the VIP. When the old holder comes back, the
VIP stays with its new holder. Clients with an open connection to the old holder notice only when
the connection times out. A cluster without etcd quorum has no holder, because no node can win the
election.

`chalkctl status` shows the role of a bootstrapped control plane in a cluster with a VIP:

```text
vip: holder
```

The other control planes show `vip: standby`.

## Change the control planes through etcd

etcd's membership decides which control planes count towards the quorum, so every change updates
etcd before or after the machine changes:

```mermaid
flowchart TD
    change{"Change"}
    change -->|add| file["Add the node's file and its entry in a pool"]
    file --> install["chalkctl install"]
    install --> apply["chalkctl config apply --cluster lab"]
    apply --> join["The node joins etcd as a learner, then as a voter"]
    change -->|remove for good| remove["chalkctl node remove"]
    remove --> off["Power off, delete from its pool"]
    change -->|replace a failed machine| member["chalkctl k8s etcd-remove-member"]
    member --> install
    change -->|all others lost for good| recover["chalkctl k8s etcd-recover"]
    recover --> install
    change -->|reinstall| keep["chalkctl node remove --keep-name"]
    keep --> installer["Boot the installer"]
    installer --> install
```

The removals refuse to leave fewer healthy voters than etcd's quorum. `etcd-recover` is for an etcd
that has lost its quorum, and refuses while etcd still has one.

## Add a control plane

Write the new node's file with `type: controlplane`, add it to its pool's `machines` with its
address and file, install it, and run `chalkctl config apply --cluster lab`. The bring-up skips the
cluster's bootstrap, which the secrets file records, and gives the new node its materials; the node
then joins as cp2 and cp3 did.

Grow to five control planes, not four. Four voters need three for a quorum, so they tolerate one
failure, the same as three.

A cluster with a `ClusterRegistry` needs the new control plane's address in its `endpoints` on
every node first, because every control plane serves the cluster registry, as
[The cluster registry](cluster-registry.md) describes.

## Remove a control plane

[`chalkctl node remove`](https://chalkos.dev/reference/cli/chalkctl_node_remove/) takes a control
plane out of the cluster and retires its name. The k8s flavor's remove phase drains the node
through another control plane and runs [`etcd-leave`](../reference/operations.md#etcd-leave) on
the node: it releases the VIP, has the other voters remove its member, stops its control plane,
deletes its etcd data and records that it left. Then chalkctl retires the name, and the revoke
phase deletes the node's Node and adds the name to the cluster's admission policy for retired
names:

```sh
chalkctl node remove cp3 --secrets=lab.json
```

The run of the e2e test, which removed the worker w1, reads:

```text
k8s (lab): remove drain on cp1: OK "cordoned, evicted 0 pods, kept 4"
retired: w1 (cluster lab). The name can never be issued again.
trust generation 1 → 2
k8s (lab): revoke revoke on cp1: OK "w1 added to the admission-policy list; its Node deleted"
pushed to 2 of 2 nodes
chalkctl: remove w1 from MachinePool lab (/build/cl3627541054/state/chalklab/k8s-cluster/chalkos.yaml); a retired name can't be listed
```

Then power the machine off, and delete the node from its pool and its file from the repository, as
the last line asks. In a cluster with a `ClusterRegistry`, take its address out of `endpoints` and
apply the config to every remaining node.

The leave is refused when the voters left would have fewer healthy members than their quorum,
because etcd would then stop accepting writes. With cp2 down, the removal of cp3 stops at the
leave with a message such as
`without cp3 etcd has 2 voters, 1 healthy, fewer than the 2 a quorum needs`. Bring the unhealthy
member back first; [`chalkctl k8s etcd-members`](../reference/operations.md#etcd-members) shows
which one it is. A remove phase that fails retires nothing, so the same command run again
continues, also when the node had left etcd already. The drain cordons the node, and the remove
phase has no step that uncordons it. To keep a node whose drain or leave was refused, uncordon it
and remove the annotation with which the drain marked its cordon:

```sh
kubectl uncordon cp3
kubectl annotate node cp3 chalkos.dev/upgrade-cordon-
```

If the annotation stays, the node's next rolling reboot takes a later `kubectl cordon` for the
drain's own and undoes it.

A node whose Node never registered, as after a failed first boot, has nothing to drain, so its
removal goes on without a drain. A control plane that never started joining etcd cannot be removed
this way. The leave is refused with `NOT_ETCD_MEMBER`, because the node could join later under the
retired name. If the node's state is `no materials`, the leave answers `RETRY` instead and the
command repeats it without end, so interrupt the command. In both cases power the machine off, then
retire its name with
[`chalkctl node revoke --retire`](https://chalkos.dev/reference/cli/chalkctl_node_revoke/), which
skips the drain and the leave:

```sh
chalkctl node revoke cp3 --retire --secrets=lab.json
```

## Replace a failed machine

A control plane whose machine is gone cannot leave by itself, because the leave runs on the node.
Remove its member through the other control planes with
[`etcd-remove-member`](../reference/operations.md#etcd-remove-member), which takes the node's
name or the member's ID:

```sh
chalkctl k8s etcd-remove-member --member cp3 --secrets=lab.json
```

The control plane that removes it answers `removed the etcd member cp3 (<id>)`. The same quorum
guard applies. `--ignore-quorum` skips it, and etcd then accepts no writes until enough of the
remaining members are healthy again. If etcd has already lost its quorum, it cannot remove a member
at all. [Recover from the last control plane](#recover-from-the-last-control-plane) covers that
case.

Then install the replacement machine under the same name, with the addresses of the node's
`Network` document, so the cluster files' address stays right. Change its `SystemDisk` if the
new disk has another serial number or path. Boot it into the installer and install it, with
`--wipe-disk` when its disk holds data, and give it its materials:

```sh
chalkctl install cp3 --secrets=lab.json --address=<address> --fingerprint=<fingerprint> \
  --wipe-disk
chalkctl config apply --cluster lab --secrets=lab.json
```

The node joins etcd as a new member. The old machine's node certificate stays valid until it
expires; when the old disk may turn up again, revoke it first with
[`chalkctl node revoke`](https://chalkos.dev/reference/cli/chalkctl_node_revoke/), as
[Add and remove nodes](https://chalkos.dev/operate/add-remove-nodes/) describes.

## Reinstall a control plane

A control plane that keeps its machine but starts over, for a new disk layout or a lost STATE,
leaves etcd first and keeps its name, then is reinstalled:

```sh
chalkctl node remove cp3 --keep-name --secrets=lab.json
chalkctl node revoke cp3 --secrets=lab.json
chalkctl install cp3 --secrets=lab.json --address=<address> --fingerprint=<fingerprint> \
  --wipe-disk
chalkctl config apply --cluster lab --secrets=lab.json
```

`--keep-name` runs the remove phase, the drain and the leave, and retires nothing.
`chalkctl node revoke` sets a cutoff for the name, so the certificates the node held before stop
working and the ones the install issues work. Before the install, boot the machine into the
installer through its BMC or boot menu: an installed node runs no maintenance mode, so
`chalkctl install` cannot reach it before.
`chalkctl k8s etcd-leave --node cp3` takes the node out of etcd alone, without the drain.

## Recover from the last control plane

When cp2 and cp3 are lost, etcd on cp1 has no quorum. The API server is down and nobody holds the
VIP, while the pods that already run keep running.
[`etcd-recover`](../reference/operations.md#etcd-recover) makes cp1 etcd's only member again, with
the data cp1 holds.

First power the lost machines off for good. A machine that is only unreachable may still run the
cluster: if cp2 and cp3 reach each other but not cp1, they have a quorum, and the recovery would
make a second cluster next to theirs. The command refuses while one of them, or a ready API server
at the cluster's endpoint, answers cp1. It cannot tell a machine that is off from one behind a
network partition. Only you can, and `--lost` is where you say so.

If one of the two can come back with its disk intact, start it instead. etcd then has its quorum
again and loses nothing, and [Replace a failed machine](#replace-a-failed-machine) covers the other.

The recovery cannot be undone:

- Writes that cp1 had not received when the others failed are lost. The cluster's resource versions
  then go back too, so a controller that has seen a newer one may need a restart.
- chalkos-k8s cannot copy etcd's data beforehand, because it has no backup command and a node has no
  shell.
- etcd keeps its cluster ID, so the secrets file stays valid. If the lost machines still run the
  cluster, or start again from their old disks, neither chalkctl nor a node's status can tell the
  two clusters apart by that ID.

Name the control plane that is left, and every other member of etcd:

```sh
chalkctl k8s etcd-recover --node cp1 --lost cp2,cp3 --secrets=lab.json
```

An incomplete or mistyped `--lost` is refused, and the refusal names the members as cp1 knows them.
Compare that list with your machines before you repeat it. If it names one you replaced long ago, or
lacks one you added, cp1 was off or cut off meanwhile and its data is just as old. While the
recovery runs, the hook answers `RETRY` with the current step, and cp1's Kubernetes line in
`chalkctl status` shows it too. At the end cp1 answers
`etcd <id> runs on cp1 alone; removed cp2 and cp3; reinstall their machines before they join again, and never start their old disks`.
cp1's API server then starts again, and cp1 takes the VIP once it is ready.

If the answer is `RECOVERY_FAILED`, its message names the cause. Keep the lost machines off: etcd on
cp1 may already have removed them, and their old disks would then run a second cluster. Run the same
command again, also after cp1 or its agent restarted in the middle. If it then answers `OWN_MEMBER`,
the recovery took effect, and etcd has cp1 as its only member.

Reinstall the lost control planes only after the command succeeded or answered `OWN_MEMBER`. Until
they have joined, the cluster has one etcd member, and no other copy of its data. If an old disk may
turn up again, revoke its node's certificates first. That does not keep an old control plane out of
etcd, because its disk holds the key of etcd's CA, so never start it. Then boot each machine into the
installer through its BMC or boot menu, never from its old disk, and install it. Once both have
rebooted, bring them back with one `config apply`:

```sh
# Only if the old disks may turn up again.
chalkctl node revoke cp2 --secrets=lab.json
chalkctl node revoke cp3 --secrets=lab.json

chalkctl install cp2 --secrets=lab.json --address=<address> --fingerprint=<fingerprint> \
  --wipe-disk
chalkctl install cp3 --secrets=lab.json --address=<address> --fingerprint=<fingerprint> \
  --wipe-disk
chalkctl config apply --cluster lab --secrets=lab.json
```

They join etcd one after the other, as new members. The recovery removed their old ones, so
`etcd-remove-member` is not needed. If a lost control plane held
[etcd's restart reservation](../reference/operations.md#etcd-restart-lock), it ends with its lease,
after 30 minutes at most, or with `chalkctl k8s etcd-restart-unlock`.

A cluster of five control planes has no quorum either once three are lost. Keep one of the two that
are left and power the other off as well, because the command refuses while it answers. If one of
them was off, or cut off from the other control planes, before the quorum was lost, its data is
older, so keep the other one. How long a machine has been running does not tell. Then name all four
others in `--lost`.

If you do not know which data is newer, check the recovered cluster's objects before you reinstall
any machine. If some are missing, the other machine's disk may still have them. This is the one case
in which an old disk may start again: power the recovered control plane off for good first, then
start the other one and run `etcd-recover` on it, with the recovered one among the members in
`--lost`. Never let both run at the same time.

## Plan for an etcd without backups

chalkos-k8s has no command that snapshots etcd or restores it. Three control planes survive the loss
of one machine, but they do not bring back an object someone deleted. A cluster that loses two of
its three control planes at once loses etcd's quorum, and its API server is down until one of them
comes back or you [recover etcd from the one left](#recover-from-the-last-control-plane). That needs
the etcd data of one control plane: if all three disks are lost, so is the cluster's state. Back up
what the workloads keep with a tool that works at the Kubernetes level.

## Check that it worked

List etcd's members, which needs a reader client file or the secrets file:

```sh
chalkctl k8s etcd-members --secrets=lab.json
```

The table has the columns of the e2e test's single control plane, a row per member:

```text
NAME  ID                VOTER  LEADER  HEALTHY  PROBLEM
cp1   2ba6e48b8cf1a0c1  true   true    true
```

Expect three rows, each `true` under `VOTER` and `HEALTHY`, and one `true` under `LEADER`. A member
that still joins shows `false` under `VOTER`, and an unhealthy one names its problem. Then check
that the API server answers through the VIP:

```sh
kubectl --kubeconfig=kubeconfig get nodes
```

`chalkctl status` of each control plane reads `kubernetes: control plane, bootstrapped`,
`control plane: current` and `etcd: voter`, as in the e2e test's status of cp1:

```text
kubernetes: control plane, bootstrapped
node ready: True
versions: API server 1.37.3, kubelet 1.37.3, control-plane pods current
control plane: current
etcd: voter, leader, cluster 8138989705488bf0
```

`control plane: current` means the node's API server and etcd serve the certificates the node
holds, its API server answers ready, and its static pods run on its current files. In a cluster
with a VIP, a `vip:` line follows it.

## If something goes wrong

These failures are specific to control planes.

### A control plane cannot rejoin etcd

A control plane's Kubernetes line in `chalkctl status` names what holds it back, and the fix:

| Status | Cause | Fix |
| --- | --- | --- |
| `preparation failed: pinned address ... is not present` | The node booted without one of the addresses it was pinned to when it became an etcd member. | Restore the address and reboot, or take the node out, as [A control plane lost its pinned address](#a-control-plane-lost-its-pinned-address) describes. |
| `joining the cluster at ...: etcd has a member <node> already; remove it with chalkctl k8s etcd-remove-member --member <node>` | The node was reinstalled without leaving etcd, and its old member is still there. | Run the command the status names. The node tries again every 10 seconds and joins. |
| `left etcd; reinstall the node to join the cluster again` | The node left etcd. | Reinstall it. |
| `etcd data missing: restore etcd or reinstall the node` | The node is an etcd member, but VAR lost its etcd data. | chalkos-k8s cannot restore etcd's data. Remove its member with `chalkctl k8s etcd-remove-member --member <node>`, then reinstall it. |
| `joining the cluster at ...: the node's etcd member was removed while joining; run chalkctl k8s etcd-leave --node <node> and reinstall the node` | An operator removed the member while the node was joining. | Run the command the status names, then reinstall the node. |
| `joining the cluster at ...: etcd data from an earlier membership is present on VAR; run chalkctl k8s etcd-leave --node <node> and reinstall the node` | VAR holds etcd data of an earlier membership. | Run the command the status names, then reinstall the node. |

### A control plane lost its pinned address

A pinned control plane that boots without one of its addresses, after a cabling or switch change
for example, waits `spec.nodeIP.timeout` seconds of the `Cluster` document, 300 by default. Then it
runs neither etcd nor the kubelet, and its Kubernetes line reads:

```text
kubernetes: control plane, preparation failed: pinned address 192.168.1.13 is not present, 5m0s after chalkos-node-addresses.target; restore it, or remove the node's etcd member with chalkctl k8s etcd-remove-member --member cp3 and reinstall the node
```

The other two keep the cluster running. Restore the address and reboot the node, or take it out.
Its own etcd member does not answer, so `chalkctl k8s etcd-leave --node cp3` refuses without
`--through-others`. With `--through-others` it removes the member through the others and cleans
up the node. Then reinstall it.

[Recover a node](https://chalkos.dev/operate/recover-node/) covers nodes that do not unlock or
boot. [Troubleshoot Kubernetes](troubleshooting.md) starts from symptoms.

## What next

- [Upgrade Kubernetes](upgrade-kubernetes.md) rolls a new release through the control planes one
  at a time.
- [Add and remove nodes](https://chalkos.dev/operate/add-remove-nodes/) covers workers and the
  retired names.
- [The control plane](../how-it-works/control-plane.md) explains bootstrap, join and the static
  pods.
- [chalkctl k8s operations](../reference/operations.md) lists the etcd operations and their flags.
