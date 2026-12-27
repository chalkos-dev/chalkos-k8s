---
title: "Run a cluster in containers"
description: "Run a chalkos-k8s control plane and worker as privileged Docker or containerlab containers on one Linux host, for tests and labs"
---

# Run a cluster in containers

This guide runs a Kubernetes cluster of one control plane, `cp1`, and one worker, `w1`, as Docker
containers on one Linux host, as kind does. Each node runs the image's own systemd, chalkd,
containerd and kubelet on the host's kernel, and chalkctl operates the nodes as it operates
machines: `chalkctl config apply` brings the cluster up, and `chalkctl status` reports each node.
At the end both nodes are `Ready` and a pod has run on `w1`. A last section runs the same nodes in
containerlab.

Container nodes are for tests and labs. They share the host's kernel and run privileged, so they
have none of a node's Secure Boot, TPM, verified root or disk encryption, and a workload that
escapes its pod reaches the host. chalkos's [Run a node in a container](https://chalkos.dev/operate/container/)
describes the container platform these images build on.

In short:

```sh
sudo modprobe -a overlay br_netfilter vxlan nf_tables
sudo sysctl -w vm.overcommit_memory=1 vm.panic_on_oom=0 kernel.panic=10 kernel.panic_on_oops=1 \
  kernel.keys.root_maxkeys=1000000 kernel.keys.root_maxbytes=25000000
nix build .#k8s-container -o images/k8s-container
chalkctl node state cp1 --out state/cp1
chalkctl node state w1 --out state/w1
./images/k8s-container/stream | docker load
docker network create --ipv6 --subnet 192.168.100.0/24 --subnet fd00:100::/64 lab
docker run -d --name cp1 --hostname cp1 --privileged --cgroupns=private --tty --read-only \
  --tmpfs /run:nosuid,nodev,noexec --tmpfs /tmp:nosuid,nodev,noexec \
  -v "$PWD/state/cp1:/state" -v cp1-var:/var \
  --network lab --ip 192.168.100.11 --restart on-failure chalkos/k8s-container:7c6def917514
# the same for w1 at 192.168.100.12
chalkctl config apply --cluster lab
chalkctl k8s kubeconfig --cluster lab --kubeconfig kubeconfig
```

## How a container node differs from a machine

A container node runs the same units, outputs, effects and hooks as a node on a machine. What
needs a disk, firmware or a kernel of its own works differently:

- The node starts installed. `chalkctl node state` writes the directory an install leaves on
  STATE, the node's partition of identity and config, and the container mounts it at `/state`.
  chalkd refuses `chalkctl install` and `chalkctl upgrade`; a new image means a new container.
- The node runs privileged, because containerd and the kubelet create cgroups, network namespaces
  and mounts for the pods. chalkd's `container-init`, the image's entry point, makes the host's
  kernel settings outside `/proc/sys/net` read-only and hides the host's terminals and hardware
  watchdogs before it starts systemd.
- The host loads the kernel modules and sets the kernel-wide sysctls that the image sets on a
  machine, as [the host](#prepare-the-host) lists them. The image sets the sysctls of the
  container's network namespace alone.
- A restart of the container is the node's reboot. chalkd refuses `chalkctl node reboot`.
- The features that load kernel modules of their own, `ceph`, `kubevirt`, `longhorn` and `nvidia`,
  are off by default, as [Storage and GPUs](../k8s/storage-and-gpu.md) lists them.
- The kubelet starts with the host's swap and evicts pods and collects images by no disk usage,
  because the host's disk holds more than the node's files. kube-proxy leaves the host's
  `nf_conntrack_max` as it is.
- Docker gives each node its address on `eth0`, which the node leaves unmanaged. The control
  plane's address is fixed: it is the cluster's endpoint and is in the API server's certificate,
  so Docker gives it the same address at every start.
- A cluster's nodes are all containers or all machines. The control plane renders kube-proxy's
  DaemonSet once for the whole cluster from its own platform, so a control plane on a machine
  would give workers in containers a kube-proxy that mounts the `/lib/modules` they lack.

## Before you begin

You need:

- an x86-64 Linux host with Docker 27.0 or later on cgroup v2, and root on it to load kernel
  modules and set sysctls. `--cgroupns` needs Docker 20.10, and an IPv6 network without settings
  in the Docker daemon's configuration needs 27.0. An arm64 host can run the published arm64
  image, which no test covers; [Use a published image instead](#use-a-published-image-instead)
  says what to set;
- [Nix](https://nixos.org/download/) with flakes, chalkctl of the chalkos release chalkos-k8s
  pins, and kubectl;
- about 2 GiB of free memory and 5 GiB of free disk for the two nodes and their images.

### Prepare the host

The nodes run on the host's kernel, so the host loads the kernel modules that a machine's image
loads at boot. containerd needs `overlay`, kube-proxy and flannel need `br_netfilter` and
`nf_tables`, and flannel's VXLAN needs `vxlan`:

```sh
sudo modprobe -a overlay br_netfilter vxlan nf_tables
```

The kubelet checks the kernel's tunables at its start and stops when one differs from the value
it needs. A container node cannot set them, because they belong to the host's kernel, so the host
sets them:

| Sysctl | Value |
| --- | --- |
| `vm.overcommit_memory` | `1` |
| `vm.panic_on_oom` | `0` |
| `kernel.panic` | `10` |
| `kernel.panic_on_oops` | `1` |
| `kernel.keys.root_maxkeys` | `1000000` |
| `kernel.keys.root_maxbytes` | `25000000` |

```sh
sudo sysctl -w vm.overcommit_memory=1 vm.panic_on_oom=0 kernel.panic=10 kernel.panic_on_oops=1 \
  kernel.keys.root_maxkeys=1000000 kernel.keys.root_maxbytes=25000000
```

These sysctls are host-wide: they change the host's kernel, not only the nodes'. `sysctl -w`
lasts until the host reboots; a file in `/etc/sysctl.d` keeps them. Consider
`kernel.panic_on_oops=1` on a workstation before you keep it: the host then panics on any kernel
oops, and with `kernel.panic=10` reboots 10 seconds later.

A kubelet that finds another value names it in its log, which `chalkctl logs cp1 --unit kubelet.service`
shows. The bridge's sysctls, `net.bridge.bridge-nf-call-iptables` and
`net.bridge.bridge-nf-call-ip6tables`, belong to the container's network namespace, so the image
sets them once the host has loaded `br_netfilter`.

Each node's pods watch files with inotify, and every node counts against the host's per-user
limits, as kind's nodes do. Hosts with the kernel's defaults run out of inotify instances with a
few nodes; kind's [known issues](https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files)
raise them:

```sh
sudo sysctl -w fs.inotify.max_user_watches=524288 fs.inotify.max_user_instances=512
```

On hosts with AppArmor, such as Ubuntu and Debian, Docker runs privileged containers unconfined,
so no AppArmor option is needed.

## Build the image

The image's entry in the flake's `mkImages` names the `container` platform. The
[lab template](https://github.com/chalkos-dev/chalkos-k8s/tree/main/templates/lab) builds a KVM
image; a container image takes the same module:

```nix title="flake.nix"
images = chalkos.lib.mkImages {
  revision = self.rev or self.dirtyRev or null;
  images = [
    {
      name = "k8s-container";
      platform = "container";
      modules = [ chalkos-k8s.nixosModules.k8s ];
    }
  ];
};
```

```sh
nix build .#k8s-container -o images/k8s-container
```

The build gives two things. `images/k8s-container/image` is the image directory that chalkctl
reads, and `images/k8s-container/stream` is a program that writes the runnable OCI image for
`docker load`. chalkos-k8s's own flake builds `k8s-<minor>-container` for each Kubernetes minor
it pins, such as `k8s-1-37-container`.

### Use a published image instead

Each chalkos-k8s release publishes `k8s-<minor>-container` beside the KVM and metal images, such
as `ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-container`. The release notes list each image's
reference with its digest. The image carries its contract, the metadata and schemas that chalkctl
checks a config against, as an OCI referrer of the runnable image, signed with cosign like the
image itself. chalkos's [Container images in registries](https://chalkos.dev/reference/image-layout/#container-referrers)
describes the layout.

One reference then serves chalkctl and Docker. The cluster files name it as an `oci` source in
place of the `directory` source below, and chalkctl finds the contract through the runnable
image:

```yaml title="chalkos.yaml"
spec:
  images:
    k8s-container:
      source: {oci: "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-container:<tag>@sha256:<digest>"}
```

Docker pulls the same reference, which the `docker run` lines and containerlab's `image` then
name in place of the local tag `chalkos/k8s-container:7c6def917514`:

```sh
image=ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-container:<tag>@sha256:<digest>
docker pull "$image"
```

Pin the image by its digest in both places. chalkctl resolves a tag once per command and Docker
at each pull, so a tag that moves in between would give the container another image than the one
`chalkctl node state` wrote the config slot for. The digest names an index with a runnable image for
x86-64 and one for arm64, and each pins its own contract, so the digest fixes the contract too.
`cosign verify` checks the image as the release notes show; the digests of the contracts, which the
notes list too, verify the same way.

Docker pulls the image of its host's architecture, and chalkctl takes the x86-64 one unless the
cluster files set
[`architecture: arm64`](https://chalkos.dev/reference/cluster-files/#architecture). On an arm64
host, set it on the nodes' MachinePool so that both use the same image. No test runs the arm64
container image.

## Write the cluster files

The cluster files name the image and the nodes with the addresses Docker gives them:

```yaml title="chalkos.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: lab}
spec:
  flavor: k8s
  images:
    k8s-container: {source: {directory: images/k8s-container/image}}
  secrets: {file: {path: lab.json}}
  files: [cluster/*.yaml]
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: containers}
spec:
  clusterRef: {name: lab}
  imageName: k8s-container
  machines:
    cp1: {address: 192.168.100.11, files: [nodes/cp1.yaml]}
    w1: {address: 192.168.100.12, files: [nodes/w1.yaml]}
```

`cluster/` holds the cluster's Kubernetes documents, here those of the lab template: the
`Cluster` and `Flannel` documents in `cluster/cluster.yaml`, and the `Endpoint` of the API server
at cp1's address in `cluster/endpoints.yaml`. [Configure Kubernetes](../k8s/configure.md)
describes them.

Every node's config holds a `SystemDisk`. A container has no disk of its own, so the `SystemDisk`
names `/dev/null` and encrypts nothing; the container ignores it. A node's file needs no `Network`
document for `eth0`:

```yaml title="nodes/cp1.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Node
metadata: {name: default}
spec:
  type: controlplane
---
apiVersion: storage.chalkos.dev/v1alpha1
kind: SystemDisk
metadata: {name: system}
spec:
  disk: {path: /dev/null}
  encryption: {mode: none, fallback: none}
```

`nodes/w1.yaml` is the same with `type: worker`. Generate the secrets file, add the Kubernetes CAs
the image declares, and check the config against the image:

```console
$ chalkctl gen secrets --cluster lab --plaintext
...
wrote lab.json: cluster lab, cluster CA chalkos cluster CA lab 2026-12 (sha256:6c6d92be…)
wrote lab.pub.json
$ chalkctl secrets sync --cluster lab
lab.json: nothing to change
$ chalkctl validate
cp1: valid for the image k8s-container (k8s-container on container, root hash 7c6def917514), config 3d26ae7f57a524beeb5e9f122b976eb8aac3adcc94670c21f9a8a2a29647f004
warning: node cp1: its SystemDisk's encryption.mode is none, so STATE, which holds the node's keys and secrets, is not encrypted
w1: valid for the image k8s-container (k8s-container on container, root hash 7c6def917514), config c5e70b9ba82950801160b56a45606c1ed5ccca681be0afa35480daf8c9e97603
warning: node w1: its SystemDisk's encryption.mode is none, so STATE, which holds the node's keys and secrets, is not encrypted
```

The warning holds for every container node: its STATE is a directory on the host.

!!! info "The secrets file is in plain text"

    This guide keeps `lab.json` in plain text for simplicity. It holds the cluster's private keys,
    so a cluster that outlives a test encrypts it with age or SOPS, as
    [Manage secrets](https://chalkos.dev/operate/secrets/) describes.

## Write the nodes' state

[`chalkctl node state`](https://chalkos.dev/reference/cli/chalkctl_node_state/) writes what an
install leaves on a node's STATE, without reaching the node: its key and certificate, the
cluster's trust and its config in the config slot of its image.

```console
$ chalkctl node state cp1 --out state/cp1
cp1: wrote an installed state for image k8s-container (container, root hash 7c6def917514), config 3d26ae7f57a524beeb5e9f122b976eb8aac3adcc94670c21f9a8a2a29647f004 to state/cp1
$ chalkctl node state w1 --out state/w1
w1: wrote an installed state for image k8s-container (container, root hash 7c6def917514), config c5e70b9ba82950801160b56a45606c1ed5ccca681be0afa35480daf8c9e97603 to state/w1
```

The nodes hold no Kubernetes materials yet; the bring-up delivers them.

## Start the containers

Load the OCI image into Docker. The tag is the first 12 characters of the image's root hash:

```console
$ ./images/k8s-container/stream | docker load
Loaded image: chalkos/k8s-container:7c6def917514
```

Create the nodes' network and start each node at its address:

```console
$ docker network create --ipv6 --subnet 192.168.100.0/24 --subnet fd00:100::/64 lab
$ docker run -d --name cp1 --hostname cp1 --privileged --cgroupns=private --tty --read-only \
    --tmpfs /run:nosuid,nodev,noexec --tmpfs /tmp:nosuid,nodev,noexec \
    -v "$PWD/state/cp1:/state" -v cp1-var:/var \
    --network lab --ip 192.168.100.11 --restart on-failure chalkos/k8s-container:7c6def917514
$ docker run -d --name w1 --hostname w1 --privileged --cgroupns=private --tty --read-only \
    --tmpfs /run:nosuid,nodev,noexec --tmpfs /tmp:nosuid,nodev,noexec \
    -v "$PWD/state/w1:/state" -v w1-var:/var \
    --network lab --ip 192.168.100.12 --restart on-failure chalkos/k8s-container:7c6def917514
```

The options set the container up as a node needs it:

| Option | Why |
| --- | --- |
| `--privileged` | containerd and the kubelet create the pods' cgroups, namespaces and mounts. |
| `--cgroupns=private` | systemd manages the container's own cgroup tree. container-init refuses to start without it. |
| `--tty` | systemd writes its boot messages to the terminal, which `docker logs cp1` shows. |
| `--read-only` | The image's root stays as built, as a machine's verified root does. |
| `--tmpfs /run`, `/tmp` | systemd needs both writable; `noexec` keeps programs to the image's store. |
| `-v "$PWD/state/cp1:/state"` | The node's STATE: identity, trust, config slots and materials. |
| `-v cp1-var:/var` | The node's VAR: etcd's data, containerd's images and the journal, kept across restarts. The image mounts containerd's and the kubelet's directories with `exec`. |
| `--network lab --ip 192.168.100.11` | The address the cluster files and the `Endpoint` name, the same at every start. |
| `--restart on-failure` | A node that powers off stays down. |

The host reaches the nodes' addresses over the network's bridge, so chalkctl and kubectl need no
published ports. Docker turns IPv6 off in a container on a network without an IPv6 range, and the
node's networkd and sysctls expect it on, so the network has one also for an IPv4 cluster.

chalkd answers once systemd has started it:

```console
$ chalkctl status cp1
cp1: healthy
config 3d26ae7f57a524beeb5e9f122b976eb8aac3adcc94670c21f9a8a2a29647f004 (the cluster files')
activated config unrecorded
platform container (the cluster files')
image 7c6def917514
module policy: not applicable (the node runs on its container host's kernel)
OUTPUT        HASH          STATE
chrony        0af9b0bd41ca  rendered
k8s-bfd       e3b0c44298fc  rendered
k8s-cluster   5acd8f255e1b  rendered
k8s-frr       c3cf683a38aa  rendered
k8s-registry  e3b0c44298fc  rendered
networkd      e3b0c44298fc  rendered
kubernetes: control plane, no materials
versions: API server 1.37.3, kubelet 1.37.3
certificates:
  node        expires 2027-12-12
  cluster CA  expires 2036-12-09
trust:
  cluster CA   6c6d92be73720229
  node issuer  6dcd1449e465a629 (issues)
time: the host's clock
```

## Bring the cluster up

[Bring up a cluster](../k8s/bootstrap.md) describes the bring-up, which is the same as on
machines. cp1 pulls the control plane's images from their registries at its first start, which
the `RETRY` lines wait for:

```console
$ chalkctl config apply --cluster lab
bootstrap lab on cp1
  materials cp1
  bootstrap on cp1: RETRY "etcd cluster 8138989705488bf0; its Node is not Ready yet: False"
  bootstrap on cp1: RETRY "etcd cluster 8138989705488bf0; its control plane is not ready yet: kube-scheduler is not Ready"
  bootstrap on cp1: RETRY "etcd cluster 8138989705488bf0; its control plane is not ready yet: kube-controller-manager is not Ready"
  bootstrap on cp1: OK "bootstrapped already: etcd cluster 8138989705488bf0"
  store     lab initialized, cluster ID 8138989705488bf0
  materials w1
join w1: joined
cluster: health OK
plan: k8s/plan on cp1 (running image), descriptor sha256:f3648c278e2f…
cp1 runs config 3d26ae7f57a524beeb5e9f122b976eb8aac3adcc94670c21f9a8a2a29647f004 already
cp1: waiting for k8s to serve with the config
cp1: delivered gate components-current on cp1: OK "its components are current"
w1 runs config c5e70b9ba82950801160b56a45606c1ed5ccca681be0afa35480daf8c9e97603 already
w1: waiting for k8s to serve with the config
w1: delivered gate components-current on w1: OK "its components are current"
```

Get a kubeconfig and check the nodes. It names the API server at cp1's address, which the host
reaches:

```console
$ chalkctl k8s kubeconfig --cluster lab --kubeconfig kubeconfig
issue   credential from lab/ca, CN=admin O=chalkos:cluster-admins, 8h OK  sha256:edaec28d5c1d… (credential, redacted)
render  kubeconfig                                          OK
wrote kubeconfig (mode 0600)
$ kubectl --kubeconfig kubeconfig get nodes -o wide
NAME   STATUS   ROLES           AGE     VERSION   INTERNAL-IP      EXTERNAL-IP   OS-IMAGE                KERNEL-VERSION   CONTAINER-RUNTIME
cp1    Ready    control-plane   5m52s   v1.37.3   192.168.100.11   <none>        NixOS 27.05 (Axolotl)   7.2.7 (amd64)    containerd://2.4.1
w1     Ready    <none>          45s     v1.37.3   192.168.100.12   <none>        NixOS 27.05 (Axolotl)   7.2.7 (amd64)    containerd://2.4.1
```

The kernel version is the host's. Run a pod on w1 that resolves the API server's service through
the cluster DNS on cp1:

```console
$ kubectl --kubeconfig kubeconfig run hello --image=busybox:1.37.0 --restart=Never \
    --overrides='{"spec":{"nodeSelector":{"kubernetes.io/hostname":"w1"}}}' \
    -- nslookup kubernetes.default.svc.cluster.local
pod/hello created
$ kubectl --kubeconfig kubeconfig logs hello
Server:		10.96.0.10
Address:	10.96.0.10:53


Name:	kubernetes.default.svc.cluster.local
Address: 10.96.0.1
```

`chalkctl status w1` reads `kubernetes: worker, joined` and `node ready: True`.

## Restart a node

A container has no reboot of its own. `chalkctl node reboot` drains the node as for any reboot,
and then chalkd refuses the reboot itself:

```console
$ chalkctl node reboot w1
cluster: health OK
cluster: settle 1m: OK
w1: beforeReboot action drain on cp1: OK "cordoned, evicted 0 pods, kept 3"
chalkctl: w1: reboot is unsupported on the container platform: restart the container instead; it stays cordoned; run the command again to wait for it and release it
```

Restart the container instead, and uncordon the node that the refused reboot left cordoned:

```console
$ docker restart w1
w1
$ kubectl --kubeconfig kubeconfig uncordon w1
node/w1 uncordoned
```

The restart is the node's reboot: chalkos gives it a new boot ID, and its journal starts again.
STATE and the `/var` volume stay, so containerd keeps its images, and a restarted control plane
keeps etcd's data. The node is `Ready` again within a minute, and a new pod on w1 completes as
before. Right after the restart, `chalkctl status` can still show `node ready: True` from before it,
because the kernel's boot ID is the host's and does not change.

## Remove the cluster

Remove the containers, their VAR volumes and the network:

```sh
docker rm -f cp1 w1
docker volume rm cp1-var w1-var
docker network rm lab
```

chalkd in the containers runs as the host's root, so the files it added to `state/` belong to
root: remove the directory with `sudo rm -rf state`.

## Run the cluster in containerlab

containerlab starts the same nodes from a topology file, with the nodes' network as its
management network. The topology takes the Docker cluster's network name, ranges, addresses and
`state/` directories, so [remove the Docker cluster](#remove-the-cluster) first, including
`sudo rm -rf state`. containerlab 0.78 runs `linux` nodes privileged without a setting of the
topology's; `docker inspect` shows `"Privileged": true` for them. The topology gives each node its
address and binds its STATE and VAR directories:

```yaml title="lab.clab.yaml"
name: lab
mgmt:
  network: lab
  ipv4-subnet: 192.168.100.0/24
  ipv6-subnet: fd00:100::/64
topology:
  defaults:
    kind: linux
    image: chalkos/k8s-container:7c6def917514
  nodes:
    cp1:
      mgmt-ipv4: 192.168.100.11
      mgmt-ipv6: fd00:100::11
      binds: [state/cp1:/state, var/cp1:/var]
    w1:
      mgmt-ipv4: 192.168.100.12
      mgmt-ipv6: fd00:100::12
      binds: [state/w1:/state, var/w1:/var]
```

containerlab refuses a bind whose directory does not exist, so write the states and create the
VAR directories first. The same cluster files and `chalkctl config apply` bring the cluster up:

```console
$ chalkctl node state cp1 --out state/cp1
$ chalkctl node state w1 --out state/w1
$ mkdir -p var/cp1 var/w1
$ sudo containerlab deploy -t lab.clab.yaml
...
╭──────────────┬────────────────────────────────────┬─────────┬────────────────╮
│     Name     │             Kind/Image             │  State  │ IPv4/6 Address │
├──────────────┼────────────────────────────────────┼─────────┼────────────────┤
│ clab-lab-cp1 │ linux                              │ running │ 192.168.100.11 │
│              │ chalkos/k8s-container:7c6def917514 │         │ fd00:100::11   │
├──────────────┼────────────────────────────────────┼─────────┼────────────────┤
│ clab-lab-w1  │ linux                              │ running │ 192.168.100.12 │
│              │ chalkos/k8s-container:7c6def917514 │         │ fd00:100::12   │
╰──────────────┴────────────────────────────────────┴─────────┴────────────────╯
$ chalkctl config apply --cluster lab
...
join w1: joined
...
$ kubectl --kubeconfig kubeconfig get nodes
NAME   STATUS   ROLES           AGE   VERSION
cp1    Ready    control-plane   89s   v1.37.3
w1     Ready    <none>          33s   v1.37.3
```

`sudo containerlab destroy -t lab.clab.yaml` removes the nodes and the network, and
`sudo rm -rf var state` removes the nodes' directories.

containerlab adds links between its nodes after the containers start; `Network` documents match
them by name, such as `eth1`, as chalkos's [Run a node in a container](https://chalkos.dev/operate/container/#configure-its-networks)
describes. A restarted containerlab node loses its links other than `eth0`; redeploying the lab
restores them.

## What next

- [Configure Kubernetes](../k8s/configure.md) changes the cluster's documents, which
  `chalkctl config apply` delivers to container nodes as to machines.
- [Run a node in a container](https://chalkos.dev/operate/container/) describes the container
  platform, what chalkd refuses on it and how to run a node unprivileged.
- [Quick start](../get-started/quick-start.md) runs the same cluster as virtual machines with
  Secure Boot and a TPM.
