---
title: "Upgrade Kubernetes"
description: "Move a cluster to a new Kubernetes release: the control plane through config first, then the kubelets through images of the new minor"
---

# Upgrade Kubernetes

This page is for an operator who moves a cluster to a new Kubernetes release. A release takes two
steps, because a kubelet must not be newer than the API server it talks to:

1. The control plane moves through config. The `Cluster` document names the images of the API
   server, the controller-manager, the scheduler and kube-proxy, and
   [`chalkctl config apply`](https://chalkos.dev/reference/cli/chalkctl_config_apply/) delivers
   new references to the control planes one at a time, then to the other nodes.
2. The kubelets move through images. Each image of the k8s flavor carries the kubelet of one
   Kubernetes minor, and [`chalkctl upgrade`](https://chalkos.dev/reference/cli/chalkctl_upgrade/)
   installs the image of the new minor on every node, control planes first, draining each node
   before its reboot.

The k8s flavor holds both steps to the
[Kubernetes version skew policy](https://kubernetes.io/releases/version-skew-policy/). At the end
every node runs the new release, and its Node is `Ready` and schedulable again. The second step
builds on [Upgrade nodes](https://chalkos.dev/operate/upgrade/), which covers images, staging and
rollback.

## Before you begin

- You hold the secrets file, which `chalkctl config apply` needs, and know how an upgrade runs, as
  [Upgrade nodes](https://chalkos.dev/operate/upgrade/) describes.
- The nodes reach the new release's images, in their registry, through a mirror or in the
  [cluster registry](cluster-registry.md).
- For a new minor, you have the images of the k8s flavor for it, such as `k8s-1-37-metal` or
  `k8s-1-37-kvm` from `ghcr.io/chalkos-dev/chalkos-k8s`, or images of your own built with
  `chalkos.k8s.version` set to it.
- The cluster has three control planes, for an upgrade without API downtime. A cluster with one or
  two needs `--allow-disruption`, as [Keep etcd's quorum](#keep-etcds-quorum) describes.
- kubectl is on your workstation, for the checks.

## Plan the two steps of a release

The image fixes the kubelet's release. Its build option `chalkos.k8s.version` selects a minor of
`modules/k8s/releases.nix`, each pinned to a patch release, the newest by default. The flavor
publishes an image per minor and platform, named after it, such as `k8s-1-37-kvm`. The control
plane, kube-proxy, CoreDNS, etcd and the pod sandbox run the images the `Cluster` document names,
as [Configure the cluster](configure.md) describes.

Move one minor at a time:

1. Name the new release's images in the `Cluster` document and deliver it with
   `chalkctl config apply`, as
   [Roll the control plane out through config](#roll-the-control-plane-out-through-config)
   describes.
2. Upgrade the nodes to the image of the new minor with `chalkctl upgrade`, as
   [Roll the kubelets out through images](#roll-the-kubelets-out-through-images) describes.

A patch release of the control plane is the first step alone. A patch release of the kubelet
comes with an image built from a newer `releases.nix`, and is the second step alone.

## Roll the control plane out through config

Change the four versioned references of the `Cluster` document to the new release, and the other
references when the release names new ones. Pin each by its digest:

```yaml title="cluster/cluster.yaml"
images:
  apiServer: registry.k8s.io/kube-apiserver:v1.37.3@sha256:<digest>
  controllerManager: registry.k8s.io/kube-controller-manager:v1.37.3@sha256:<digest>
  scheduler: registry.k8s.io/kube-scheduler:v1.37.3@sha256:<digest>
  proxy: registry.k8s.io/kube-proxy:v1.37.3@sha256:<digest>
  # etcd, coredns, pause and flannel as before
```

Each image's checker compares these references with its own kubelet before a node takes the
config: the API server is no older than the kubelet and at most three minors newer, the
controller-manager and the scheduler are no newer than the API server and at most one minor
older, and kube-proxy is no newer than the API server and at most three minors older. Check the
files with `chalkctl validate`, then deliver the config to every node of the cluster:

```sh
chalkctl config apply --cluster lab --secrets=lab.json
```

The config changes the API server, so chalkctl orders the run through the flavor's plan hook. The
hook runs on the first control plane by name, reads the versions every node runs, checks the new
API server against them as [Check the versions every node runs](#check-the-versions-every-node-runs)
describes, and splits the run into two stages:

1. `control-plane`: the control planes, one at a time. One that an earlier run left cordoned goes
   first, the others in the order of their names. Before each, the flavor checks on another control
   plane that etcd keeps its quorum while that control plane's API server restarts. The node gets
   the config on trial, for `--try` or else 10 minutes: its kubelet replaces the static pods of the
   API server, the controller-manager and the scheduler. chalkctl confirms the trial once the
   node's Node is `Ready` and its control-plane pods run the images the config names and are
   `Ready`.
2. `nodes`: the other nodes, once every bootstrapped control plane runs the new API server. No node
   reboots and no node drains.

The run's trail starts with the plan, as in the e2e test's bring-up, whose config changed no API
server:

```text
plan: k8s/plan on cp1 (running image), descriptor sha256:9ef3e33bfb8d…
```

Each control plane takes a few minutes while its kubelet pulls the new images and starts the static
pods again. The first control plane that runs the new config applies the add-ons too, so
kube-proxy's DaemonSet moves to the new image while the other control planes still run the old API
server. The skew policy allows kube-proxy one minor ahead of an API server only while the run goes
on, so run a minor upgrade to its end without a pause.

### Act on a node that fails its trial

The first node that fails stops the run. A control plane whose static pods do not run the new
images by the trial's deadline rolls its config back, and the nodes after it get nothing. Nodes
that run the new version keep it, which the skew policy allows. The gate's answer names what the
node lacked, such as `its control plane: kube-apiserver is not Ready`. A reference the registry
does not serve, or a pull the mirror refuses, shows that way.
`chalkctl logs cp2 --unit kubelet.service` names the image the kubelet could not pull, and
`chalkctl status cp2` prints the node's versions:

```text
versions: API server 1.37.3, kubelet 1.37.3, control-plane pods current
```

Fix the reference or the registry, then run the same command again. It skips the nodes that run
the config already and continues with the first that does not.

### Walk the control planes by hand

`--until deliver` delivers the config on trial to the first node that does not run it yet and
leaves the trial open. Repeat `chalkctl status cp1` until it shows both `control-plane pods current`
and `control plane: current`: cp1's static pods then run the new images, flags and files. Only then
confirm the trial with `chalkctl config confirm`. The same `--until deliver` command goes on with
the next node:

```sh
chalkctl config apply --cluster lab --secrets=lab.json --until deliver
chalkctl k8s etcd-restart-lock --cluster lab --secrets=lab.json
chalkctl status cp1
chalkctl config confirm cp1 --secrets=lab.json
chalkctl k8s etcd-restart-unlock --cluster lab --secrets=lab.json --holder cp1 --lease ID
chalkctl config apply --cluster lab --secrets=lab.json --until deliver
```

`config confirm` does not release [etcd's restart reservation](#keep-etcds-quorum), which the
delivery took on a cluster of three or more control planes. So `etcd-restart-unlock` does. Replace
`ID` with the lease that `etcd-restart-lock` shows right after the delivery. The next delivery
is refused until you unlock. If cp1 reserved again meanwhile or is renewing its certificates, the
unlock is refused, because its etcd member may still restart.

Do not use `--no-confirm` instead of `--until deliver` here. That run waits for etcd's health while
its own reservation counts as unhealthy, and the trial expires.

`chalkctl config rollback cp1` rolls an open trial back.

## Roll the kubelets out through images

Once every control plane runs the new API server, upgrade the nodes to the image of the new minor.
Point the cluster files' image at it, here from 1.36 to 1.37:

```yaml title="chalkos.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: lab}
spec:
  flavor: k8s
  images:
    k8s-metal: {source: {directory: images/k8s-1-37-metal}}
```

Then upgrade every node of the cluster:

```sh
chalkctl upgrade --cluster lab --secrets=lab.json
```

The plan hook compares each new image's kubelet with the oldest API server the control planes run
before any node gets an image, and refuses a kubelet that would be newer:

```text
w1: the image's kubelet 1.38.0 would be newer than the API server 1.37.3 that cp2 runs, the oldest of the cluster; upgrade the control plane first: name the new release's images in the Cluster document and deliver it with chalkctl config apply
```

The run takes the control planes first, one at a time, and then the workers in batches of
`--max-unavailable`, one by default. Each node goes through these steps, which
[`chalkctl node reboot`](https://chalkos.dev/reference/cli/chalkctl_node_reboot/) runs for one
node as well:

1. On another control plane, the flavor checks that etcd keeps its quorum while the node reboots.
2. A control plane that is an etcd member takes etcd's restart reservation, so no other control
   plane restarts its etcd member until this one is back.
3. A control plane that leads etcd hands the leadership to another member.
4. The node is drained through a control plane, within its pods' PodDisruptionBudgets.
5. The node reboots into the new image, and chalkctl waits until its boot is found healthy and its
   Node is `Ready`.
6. The node is uncordoned, and a control plane releases the reservation once its etcd member is a
   healthy voter again.

Between the nodes, chalkctl waits until the cluster's health has been OK for a minute: every etcd
voter healthy with a leader and no learner, every API server ready and every Node `Ready`. The
e2e test's reboot of its worker shows the steps:

```text
cluster: health OK
cluster: settle 1m: OK
w1: beforeReboot action drain on cp1: OK "cordoned, evicted 0 pods, kept 3"
w1: rebooting into ee2b7a7fcaa5
w1: it did not reboot yet
w1: unreachable: net/http: TLS handshake timeout
w1: its boot is not healthy yet: units the image requires are not active: k8s-agent.service is inactive, k8s-vip.service is inactive, k8s-prepare.service is activating
w1: ready gate node-ready on w1: OK "its Node is Ready"
w1: runs ee2b7a7fcaa5, found healthy
w1: afterReboot action uncordon on cp1: OK "uncordoned"
cluster: settle 1m: OK
```

## Keep etcd's quorum

Before a control plane reboots, or its API server restarts for a new config, the flavor checks on
another control plane that etcd keeps its quorum without it: the other voters must be healthy and
enough for the majority etcd needs to accept a write. While another voter is unhealthy, the check
answers RETRY with a message such as
`without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs`, until the phase's
timeout of a minute; then the run stops. `chalkctl k8s etcd-members` shows which voter is
unhealthy. Bring it back, then run the same command again. A control plane that is still joining
holds the check with `etcd member cp3 is a learner yet; it joins first`.

A control plane that renews its certificates restarts its etcd member, and so does a reboot. A
delivery may restart it too. Each takes etcd's restart reservation first, so no two of them restart
two members at once. The check counts the member of the node that holds the reservation as unhealthy
and names it:
`without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs; cp2: it holds
etcd's restart reservation`. A renewal holds the reservation until its member is a healthy voter
and serves the renewed certificate, five minutes at most. A rebooting control plane holds it until
its member is a healthy voter again; while the member stays down or a learner, the reservation
stays until its lease expires, 30 minutes after the reboot took it.
`chalkctl k8s etcd-restart-lock` shows the holder and how long the reservation lasts.
[Upgrades](../how-it-works/upgrades.md#one-etcd-member-restarts-at-a-time) explains the
reservation.

A cluster of one or two control planes loses etcd's quorum while any of them reboots, so etcd and
the API server are down until it is back. The check counts as disruptive there, and chalkctl
refuses the run unless `--allow-disruption` accepts it. The run then prints the reason and goes on,
as the e2e test's reboot of its only control plane shows:

```text
cp1: beforeReboot gate etcd-quorum: disruptive, allowed: "etcd loses its quorum while cp1 reboots, and the cluster's API is down meanwhile"
```

`chalkctl config apply` treats a new API server on such a cluster the same way, with the reason
`the API server of cp1 restarts, and with fewer than three control planes the cluster's API may be
unavailable meanwhile`.

## Drain within the PodDisruptionBudgets

The drain cordons the node and evicts its pods through the eviction API, so each pod's
PodDisruptionBudget applies. An eviction the budget does not allow yet is asked again, for up to
five minutes. The drain keeps these pods on the node:

- DaemonSet pods, which run on the node again once it is back;
- static pods, such as the control plane's own;
- finished pods;
- pods without a controller, which nothing starts elsewhere.

The drain's answer names the last kind, because those pods are gone for good if the node stays down
longer than their tolerations allow. The e2e test's reboot of cp1 shows it:

```text
cp1: beforeReboot action drain on cp1: OK "cordoned, evicted 2 pods, kept 7; keeps pods without a controller: default/server; nothing starts them elsewhere, and they are deleted for good if the node stays down longer than their tolerations allow"
```

A pod with an `emptyDir` volume stops the drain, because the eviction deletes the volume's data:

```text
pods <pods> have emptyDir volumes, whose data an eviction deletes; pass --set k8s.deleteEmptyDir=true to evict them
```

Pass `--set k8s.deleteEmptyDir=true` when that data may be lost. A budget that allows no eviction
within the five minutes stops the run, with `drain <node>: pods <pods> still run: <why>`. The run
uncordons the node before it ends. `kubectl get pdb -A` shows the budget whose `ALLOWED DISRUPTIONS`
is 0. Make room for the pods, or change the budget, then run the same command again: it continues
where it stopped.

A node that was cordoned before the run, by `kubectl cordon` for example, stays cordoned after it,
and the drain's answer reads `was cordoned before and stays so`. The uncordon touches only nodes a
drain cordoned.

## Check the versions every node runs

The plan hook holds the API server the config names to the skew policy against what every node of
the cluster runs, minor versions compared. It refuses the run before any node changes, naming the
node:

| Refusal | Rule |
| --- | --- |
| `the config names the API server <a> for <node> and <b> for <node>; deliver one version at a time` | One API server per run. |
| `images.apiServer: <version> is <n> minors newer than the API server <minor> that <node> runs; a cluster's API servers may be at most one minor apart, so upgrade one minor at a time` | The control planes' API servers stay within one minor. |
| `images.apiServer: <version> is older than the API server <minor> that <node> runs, a minor downgrade, ...; pass --set k8s.allowDowngrade=true only to undo an upgrade that some control planes have not reached` | No minor downgrade, as etcd and the API server's storage versions do not support one. |
| `images.apiServer: <version> is older than the kubelet <minor> that <node> runs; a kubelet must not be newer than the API server` | No kubelet newer than the API server. |
| `images.apiServer: <version> is <n> minors newer than the kubelet <minor> that <node> runs; ...; so upgrade the nodes' images first` | No kubelet more than three minors older. |
| `images.apiServer: <version> is of Kubernetes <major>, and <node> runs ...` | One major. |

`--set k8s.allowDowngrade=true` delivers an API server one minor older than the newest the control
planes run, while some control plane still runs that older minor: it finishes a rollback of an
upgrade that stopped halfway. The plan needs every node's versions; a node whose facts cannot be
read stops the run.

## Choose the flags

These flags of `chalkctl config apply` and `chalkctl upgrade` change how the flavor treats the
cluster. The two command references list the others.

| Flag | Default | Effect |
| --- | --- | --- |
| `--allow-disruption` | off | Lets a cluster of one or two control planes reboot one, or restart its API server, although etcd or the cluster's API is down meanwhile. |
| `--set k8s.deleteEmptyDir=true` | `false` | Also evicts pods with `emptyDir` volumes, whose data is lost. |
| `--set k8s.allowDowngrade=true` | `false` | Delivers an API server one minor older than the newest the control planes run, to undo an upgrade that some control planes have not reached. |
| `--try=<duration>` | 10 minutes for control planes | How long each control plane's trial lasts in `config apply`. |
| `--timeout=<duration>` | 30 minutes | How long `upgrade` waits for each node to come back healthy. |
| `--max-unavailable=<n>` | 1 | How many workers `upgrade` takes at once. Control planes always go one at a time. |

Raise `--max-unavailable` only when the other nodes can run the evicted pods. Pods that find no
room stay pending, and their budgets then stop the next drain.

## Check that it worked

`kubectl get nodes` shows each node's kubelet release in the `VERSION` column, and no node
`SchedulingDisabled`. `chalkctl status <node>` shows each node's versions; on a control plane the
line ends `control-plane pods current` once its static pods run the config's images:

```text
versions: API server 1.37.3, kubelet 1.37.3, control-plane pods current
```

`chalkctl k8s etcd-members` shows every control plane as a healthy voter again.
`kubectl get pods -n kube-system -o wide` lists the static pods, kube-proxy and CoreDNS.

## If something goes wrong

- `without cp1 etcd has 1 healthy voter of 3, fewer than the 2 its quorum needs`: another control
  plane is down or unhealthy. `chalkctl k8s etcd-members` shows which one.
- `...; cp2: it holds etcd's restart reservation`: cp2 renews its certificates, reboots
  or gets a config.
  `chalkctl k8s etcd-restart-lock` shows how long it holds the reservation. Run the command again
  once no one holds it.
- `etcd loses its quorum while cp1 reboots, and the cluster's API is down meanwhile`: the cluster
  has one or two control planes. Pass `--allow-disruption` when that downtime is acceptable.
- `pods ... have emptyDir volumes, whose data an eviction deletes; pass --set
  k8s.deleteEmptyDir=true to evict them`: pass the flag when the data may be lost.
- `etcd member cp3 is a learner yet; it joins first`: a control plane is still joining. Run the
  command again once it has joined.
- `drain w1: pods ... still run: ...`: a PodDisruptionBudget allowed no eviction in time.
  `kubectl get pdb -A` shows it.
- `images.apiServer: ... minors newer than the API server ...`: the config skips a minor. Name the
  next minor first, and roll the control plane out once per minor.
- `w1: the image's kubelet ... would be newer than the API server ...`: roll the control plane out
  through config first.
- `its control plane: kube-apiserver is not Ready` when a trial fails: check that the registry or
  the mirror serves the references, then run the same command again.

## What next

- [Run a highly available control plane](ha-control-plane.md) covers etcd's members.
- [Upgrade nodes](https://chalkos.dev/operate/upgrade/) covers images, staging and rollback.
- [Troubleshoot Kubernetes](troubleshooting.md) starts from symptoms.
- [Upgrades](../how-it-works/upgrades.md) explains the order and the checks.
