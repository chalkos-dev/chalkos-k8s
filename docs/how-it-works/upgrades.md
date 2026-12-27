---
title: "Kubernetes upgrades"
description: "How a new Kubernetes release reaches a cluster through the flavor's descriptor: the control plane through config, the kubelets in new images, control planes first, with etcd's quorum, drains and the version skew policy"
---

# Kubernetes upgrades

A new Kubernetes release reaches a cluster in two steps. The control plane moves first, through
config: the `Cluster` document names the new release's images, and `chalkctl config apply`
delivers it to the control planes one at a time, then to the other nodes. The kubelets follow in a
new image, because each image fixes its kubelet's release: `chalkctl upgrade` rolls the image
through the cluster, control planes first. Both commands follow the flavor's descriptor, whose
hooks check etcd's quorum, drain and uncordon nodes, and plan a change of the API server by
Kubernetes's version skew policy. The diagram shows the order of an upgrade.
[Upgrades behind quorum](course/upgrades-behind-quorum.md), a chapter of the course, steps
through both rollouts and plays the trail of a reboot behind the quorum gate.

```mermaid
flowchart LR
    cp1["Control plane 1"] --> cp2["Control plane 2"] --> cp3["Control plane 3"]
    cp3 --> batch1["Workers, batch 1"]
    batch1 --> batch2["Batch 2"]
```

[Runs from a descriptor](https://chalkos.dev/how-it-works/node/upgrades/#runs-from-a-descriptor)
describes how chalkctl runs a descriptor for any flavor. This page describes what the k8s
flavor's descriptor asks for.

## A kubelet upgrade is an image upgrade

The image fixes its kubelet's release, as
[The image fixes the kubelet, the config names the other images](overview.md#the-image-fixes-the-kubelet-the-config-names-the-other-images)
describes. A new kubelet release is a new image: chalkos-k8s publishes one per minor release and
platform, such as `k8s-1-37-kvm`, and an image built with another `chalkos.k8s.version` is one
too. The control plane, kube-proxy and the add-ons run the images the `Cluster` document names, so
their versions change with the config.

The config an upgrade carries meets the new image's change rules and its version checks, so a
config whose API server is older than the new image's kubelet is refused. The steps a single node
takes, from the image to the bless, are on
[Upgrades](https://chalkos.dev/how-it-works/node/upgrades/).

## Each node reports the versions it runs

The facts hook of every node answers the release of the API server its running config names and
the release of its image's kubelet, and on a control plane the releases its controller-manager and
scheduler pods run. The descriptor reads them as `node.status.k8s.versions`, and the node's
section of `chalkctl status` shows them:

```text
versions: API server 1.37.3, kubelet 1.37.3, control-plane pods current
```

chalkctl reads these through each node's chalkd, so the checks need no access to the Kubernetes
API from where chalkctl runs.

## The plan hook holds the API server to the skew policy

The descriptor names a change `apiServer`: the version of `images.apiServer` that a node's desired
config gives it, patch releases included. Before a delivery or an upgrade changes any node, the
engine calls the flavor's `plan` hook on the first control plane. The hook gets every node of the
cluster with what it runs and what the run gives it. A run that changes no node's API server is no
stage, and the hook only refuses an image whose kubelet would be newer than the oldest API server
the control planes run:

```text
w1: the image's kubelet 1.38.0 would be newer than the API server 1.37.3 that cp1 runs, the oldest of the cluster; upgrade the control plane first: name the new release's images in the Cluster document and deliver it with chalkctl config apply
```

A run that changes the API server is held to the skew policy against every node it reads. The hook
refuses, with the reason in brackets:

- two API server versions in the run's configs (`VERSIONS_DIFFER`): one version at a time;
- another major release (`MAJOR_DIFFERS`);
- a minor skipped either way (`MINOR_SKIPPED`): a cluster's API servers are at most one minor
  apart;
- a minor downgrade (`DOWNGRADE_UNSUPPORTED`), unless `--set k8s.allowDowngrade=true` and a control
  plane still runs the older minor, as when undoing an upgrade some control planes have not
  reached;
- a kubelet newer than the API server (`KUBELET_NEWER`) or more than three minors older
  (`KUBELET_TOO_OLD`);
- a version it cannot read (`VERSION_UNKNOWN`).

Otherwise it splits the run into two stages: the control planes first, then the other nodes, once
every bootstrapped control plane runs the new API server. When an upgrade carries both the new
release's config and images whose kubelet would be newer than the API servers the control planes
run, the first stage gives the control planes the new config on the images they run, and the
second gives every node its image. [Stages from a plan
hook](https://chalkos.dev/how-it-works/node/upgrades/#stages-from-a-plan-hook) describes how the
engine runs the stages.

## The control plane rolls out through config

`chalkctl config apply` of a config that changes the API server takes the control planes one at a
time and gives each its config on trial. One that an earlier run left cordoned goes first, the
others in the order of their names. For each control plane:

1. The `beforeDelivery` gate `etcd-quorum` asks another control plane whether etcd keeps its
   quorum while this node's API server restarts. With fewer than three voters it does not, and
   chalkctl refuses the run unless `--allow-disruption` accepts that the cluster's API may be
   unavailable meanwhile.
2. chalkctl delivers the config on trial. The node renders its cluster again, restarts
   `k8s-prepare` and the kubelet, and the kubelet replaces the static pods with ones of the new
   images.
3. The `delivered` gate `components-current` waits until the node's Node is Ready and the mirror
   pods of kube-apiserver, kube-controller-manager, kube-scheduler and etcd name the new images
   and are Ready. The kubelet replaces a static pod and its mirror pod together, so a Ready mirror
   pod that names the new image belongs to the new pod. A Node whose Ready condition names the container
   network as its only cause, `NetworkReady=false`, passes too: a cluster created without a CNI
   keeps its Nodes NotReady until one runs, and the static pods use the host's network.
4. chalkctl confirms the trial, which the node keeps only once its own health check, the kubelet's
   health included, passes.

The other nodes get the config once every control plane runs the new API server, and each passes
the same `delivered` gate, which on a worker checks its Node alone. A control plane whose static
pods do not come up by the trial's deadline stops the run, and its config rolls back. The nodes
done before it keep the new API server, which the skew policy allows. The plan hook
does not compare etcd's version. The gate checks etcd's pod all the same: the API server answers
while the previous etcd pod still runs, and the next control plane must not replace its etcd
before this one is back.

Run again, the same command continues. A node that runs the delivery's config already gets nothing,
and passes the `delivered` gate before the run goes on, as the bring-up's output shows:

```text
cp1 runs config c229b231d4dbcd1d22854f8a3be17e68f914920b47a2952811b2493e6d3a7c6f already
cp1: waiting for k8s to serve with the config
cp1: delivered gate components-current on cp1: OK "its components are current"
```

## Control planes reboot first, one at a time

`chalkctl upgrade` takes the control planes first, one at a time, when their image changes, then the
other nodes in batches of `--max-unavailable`. Within each group a node that an earlier run left
cordoned goes first, so that the run does not drain a second node while that one takes no pods. The
others go in the order of their names. This order also keeps every kubelet at or behind its API
server's version, as Kubernetes requires.

Each node passes the descriptor's phases around its reboot, as `chalkctl node reboot` does:

1. `beforeReboot`: on a control plane, the gate `etcd-quorum` asks another control plane whether
   enough of the other voters are healthy to make a majority of all voters. Then the actions run
   on a control plane: `etcd-restart-reserve` takes etcd's restart reservation in the name of a
   control plane that is an etcd member, `etcd-move-leader` hands etcd's leadership away from a
   control plane that leads, when another voter exists, and `drain` cordons the node and evicts
   its pods. Last, `vip-release` makes the VIP's holder hand it to another control plane.
2. The node activates its new image and reboots into it.
3. `ready`: the gate `node-ready` waits on the node until its Node is Ready. The status from before
   the reboot, which the API can still show, does not count. chalkctl also waits until the node's
   boot is found healthy, its health hook `node-health` included.
4. `afterReboot`: the action `uncordon` makes the node schedulable again on a control plane, and
   on a control plane `etcd-restart-release` releases etcd's restart reservation once the node's
   member is a healthy voter again. On the VIP's holder itself, `vip-resume` ends the stand-down
   that `vip-release` began, which matters only if the node did not reboot. All three are
   completion actions, so they run also after a stopped run.

Between the waves, the engine checks the cluster's health: etcd's voters healthy, no learner, a
leader, every API server ready and every Node Ready, settled for a minute. A node's own reboot
degrades that health for a while, which the descriptor expects for up to 15 minutes after a reboot
and 5 minutes after a delivery, as long as only the node itself is unhealthy.

A reboot of a control plane in the lab of the end-to-end tests, a cluster of one control plane,
prints this:

```text
$ chalkctl node reboot cp1 --allow-disruption
cp1: beforeReboot gate etcd-quorum: disruptive, allowed: "etcd loses its quorum while cp1 reboots, and the cluster's API is down meanwhile"
cluster: health OK
cluster: settle 1m: OK
cp1: beforeReboot gate etcd-quorum: disruptive, allowed: "etcd loses its quorum while cp1 reboots, and the cluster's API is down meanwhile"
cp1: beforeReboot action drain on cp1: OK "cordoned, evicted 2 pods, kept 7; keeps pods without a controller: default/server; nothing starts them elsewhere, and they are deleted for good if the node stays down longer than their tolerations allow"
cp1: rebooting into ee2b7a7fcaa5
cp1: it did not reboot yet
cp1: unreachable: net/http: TLS handshake timeout
cluster: health FAILED "none of cp1 answered: cp1: net/http: TLS handshake timeout"
cp1: its boot is not healthy yet: health check k8s/node-health: the API server is not ready
cp1: expected degradation: facts.etcd.voters.all(v, v.healthy) && facts.etcd.learners.size() == 0 && facts.etcd.leader != "" &&
facts.apiServers.all(a, a.ready) && facts.nodes.all(n, n.ready), 1m50s of 15m
cp1: ready gate node-ready on cp1: OK "its Node is Ready"
cp1: runs ee2b7a7fcaa5, found healthy
cluster: health OK
cp1: afterReboot action uncordon on cp1: OK "uncordoned"
cluster: settle 1m: OK
```

## etcd keeps its quorum while a control plane reboots

etcd needs a majority of its voting members to answer, and the API server needs etcd. Before a
control plane that is an etcd member reboots, the gate `etcd-quorum` reads etcd's members through
another control plane. It passes when enough of the other voters are healthy to make a majority of
all voters, and asks again while they are not, as right after the previous control plane came
back. A learner holds the gate until it has joined as a voter.

With one or two control planes, the others can never be a majority, so etcd and the API server are
down while one reboots. The gate is disruptive then: chalkctl refuses the run in preflight unless
`--allow-disruption` accepts it, and the gate passes without its hook. A lab's single control plane
always needs the flag.

## One etcd member restarts at a time

The quorum gate looks at etcd as it is at that moment. A certificate renewal on another control
plane restarts that node's etcd member too, and it could start while the rebooting node drains.
So each of them takes one reservation in etcd first, the key `/chalkos/k8s/etcd-restart`, and only
one node holds it at a time. A renewal of the control plane's certificates is described in
[Certificates](certificates.md#a-control-plane-issues-its-certificates-at-every-boot).

A delivery to a control plane takes the reservation too when it changes a document `k8s-prepare`
reads, because that may restart etcd for new certificates, a flag or an image. The action
`etcd-restart-release` of the `delivered` phase deletes it once the run keeps the config. After
a delivery that failed, or a trial confirmed with `chalkctl config confirm`, it stays until its lease
expires or `chalkctl k8s etcd-restart-unlock` deletes it. A rotation with `chalkctl rotate` takes
none.

Right after the quorum gate passes, the action `etcd-restart-reserve` runs on a control plane and
reserves the restart in the rebooting node's name. It checks the quorum again, with every member
whose node holds the reservation counted as down, and takes the reservation only while no other
node holds it. While another node holds it, the action answers RETRY and is asked again until the
run's `--timeout`. While the rebooting node holds it, renewals on the other control planes wait,
and the `etcd-quorum` gate of any other reboot counts the holder's member as unhealthy.

The reservation lives on an etcd lease of 30 minutes. That covers the longest drain, 10 minutes,
the hand-off of etcd's leadership and the VIPs, and the shutdown and boot of a real machine with
its firmware. No agent renews it during the reboot, so a node that never comes back holds the
other restarts back for 30 minutes at most. Then the lease expires and the others go on.
[`chalkctl k8s etcd-restart-unlock`](../reference/operations.md#etcd-restart-unlock) deletes it
sooner, while the holder and lease it names hold it.

Once the node is back, after its ready gate, the completion action `etcd-restart-release` deletes
the reservation, while the node still holds it, as soon as the node's etcd member is a healthy voter
again. Until then it answers RETRY. The next control plane's gate can then pass at once, without
waiting for the lease. A renewal releases its own reservation once its member serves the renewed
certificate and is a healthy voter, and never one a reboot took. A renewal also marks its restart in
etcd, under `/chalkos/k8s/etcd-restart-renewal`, for five minutes, including when its node holds the
reservation for a reboot already. While that mark is there, `etcd-restart-release` answers RETRY
with `waiting for the renewal of cp2's certificates to restart its etcd member`, because the kubelet
may not have restarted the member on the renewed certificate yet. The agent deletes the mark once
the member serves that certificate and is a healthy voter. A run that stops or fails after its first
action and before the reboot runs the same action. The node's member is still a healthy voter then,
so the action releases the reservation right away, unless a renewal's mark is there. A run that
stops while the node reboots, or after its gate and before any action, leaves the lease to expire.

The hook reads etcd's members to decide whether the node's reboot restarts one. A control plane that
is no etcd member reserves nothing, and workers never run the actions. With fewer than three voters,
etcd loses its quorum with any member, so a reservation would protect nothing: the reboot goes on
without one, as a renewal does.

Before a reboot, `chalkctl k8s etcd-restart-lock` shows who holds the reservation:

```console
$ chalkctl k8s etcd-restart-lock
etcd-restart-lock etcd-restart-lock on cp1                       OK  cp2 holds etcd's restart reservation since 2026-12-11T09:14:05Z, for 27m13s more at most (lease 694d7b2c1e0a5f13 of 30m0s)
```

A reboot of cp1 while cp2 holds it waits at the gate with a message that names cp2:

```text
cp1: beforeReboot gate etcd-quorum on cp2: RETRY 5s "without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs; cp2: it holds etcd's restart reservation"
```

The gate gives up after its timeout of one minute, and the run stops. A renewal holds the
reservation until its etcd member is a healthy voter and serves the renewed certificate, usually a
minute or two and five minutes at most, and another reboot until its member is a healthy voter
again. Once
`etcd-restart-lock` shows no holder, run the same command again.

## A control plane's agent drains each node

Drains run on a control plane's agent, through the hook `drain`, because an operator's client file
carries no Kubernetes credentials. The agent cordons the node, marks it with the annotation
`chalkos.dev/upgrade-cordon` and evicts its pods through the eviction API, so
PodDisruptionBudgets hold. It keeps DaemonSet pods, mirror pods and finished pods, and pods without
a controller, which nothing would start elsewhere; the hook's message names those. It waits up to
5 minutes for the evicted pods to go.

A node with pods that have emptyDir volumes is not drained by default, because an eviction deletes
their data. The drain stops, and the hook says how to go on:

```text
drain w1: pods default/cache have emptyDir volumes, whose data an eviction deletes; pass --set k8s.deleteEmptyDir=true to evict them
```

`--set k8s.deleteEmptyDir=true` evicts them, and their data goes. A drain whose pods do not stop in
time, or whose evictions the API server refuses for good, stops the run as well. After a failed
drain the run still runs the completion action `uncordon`, so the node is schedulable again when
the run ends. A node is uncordoned only if the annotation shows that a run cordoned it, so a node an
operator cordoned stays cordoned.

For recovery when the cluster cannot serve an upgrade, `chalkctl upgrade <node> --recover` skips
the descriptor's preflight, facts, roles and steps: it neither drains nor uncordons nodes, and
still waits for the new boot's health checks, as [Recover a node whose cluster is
unavailable](https://chalkos.dev/operate/upgrade/#recover-a-node-whose-cluster-is-unavailable)
explains.

## A stopped run leaves a node cordoned only after its reboot

A run stops at the first node that fails. A node that rolled back, or that did not come back
healthy and Ready in time, stays cordoned for an operator to look at, and keeps etcd's restart
reservation until its lease expires. A run also stops when a drain fails or when a control plane
would take etcd's quorum with it. Such a node has not rebooted. If the run had started to hold it,
the completion actions `uncordon` and `etcd-restart-release` release it again, and `vip-resume`
returns the VIP's holder to the election. The engine records where the run stopped, and `--resume`
continues it, as [Runs, fencing and resuming](https://chalkos.dev/operate/runs/) describes. Running
the same command again continues from what the nodes run: a node that runs the new image with a
blessed boot is skipped, or only uncordoned once its Node is Ready.

`vip-resume` runs only on the node that held the VIP when the run last read its facts. This sets
three limits:

- If the holder cannot be reached any more, for example because it went down during its drain, the
  action fails. The run then says that the node stays cordoned and records it as held, although the
  other two actions have already released it.
- If the holder's image lacks the hook, as in the first upgrade to a release that has it, the run
  skips the action. If `vip-release` had already run, the node stays out of the VIP election until
  the 10 minutes of its stand-down have passed.
- If a run is killed after `vip-release`, the next run, with or without `--resume`, no longer sees
  the node as the holder. If that run is then called off, it skips the action, and here too the
  10 minutes have to pass.

## Add-ons follow the new image and the new config

The agent applies the add-ons on every bootstrapped control plane each time its loop starts, at
boot and after the node's cluster changed among others. An image upgrade or a delivery of config
therefore rolls out changed add-ons without a separate step, as
[The control plane](control-plane.md#the-agent-applies-the-add-ons-and-the-addon-documents)
describes.

In a rollout of config, the first control plane that gets the config applies the add-ons, so
kube-proxy's DaemonSet moves to the new image then, while the other control planes still run the
old API server. Within a patch release the skew policy allows that; in a minor upgrade, kube-proxy
runs one minor ahead of the API servers not yet rolled until the rollout finishes.

## Limits

- The plan hook checks Kubernetes's
  [version skew policy](https://kubernetes.io/releases/version-skew-policy/) across the nodes for
  the API server and the kubelet alone. The image holds the controller-manager, the scheduler and
  kube-proxy to the API server and the kubelet of the same config and image.
- A control plane that stays on the old config while a rollout stopped applies the add-ons of its
  own config when its agent restarts, so kube-proxy's image may move back until the rollout
  finishes.
- Every node must answer for the plan of a new API server, since the oldest kubelet may be on any
  of them.
- A cluster of one or two control planes loses etcd's quorum, and with it the API server, while a
  control plane reboots.
- The boot's health check decides on chalkd, etcd, the API server and the kubelet, and on whether
  the units `k8s-prepare`, `k8s-agent` and `k8s-vip` are active. An image that breaks only workloads
  is blessed, and the run continues. If the image names DaemonSets in `chalkos.k8s.cni.daemonSets`,
  though, the run waits until each has a Ready pod on the node, and stops there if one does not get
  it, as [Networking](networking.md#a-cni-daemonset-installs-its-plugins-on-the-node) describes.

## Related pages

- [Upgrades](https://chalkos.dev/how-it-works/node/upgrades/): how a single node installs and boots
  a new image, and how runs follow a descriptor.
- [The control plane](control-plane.md) for etcd's membership.
- [Upgrade Kubernetes](../k8s/upgrade-kubernetes.md) for the task.
