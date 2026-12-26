---
title: "Plan a cluster"
description: "Decide the control planes, the cluster endpoint, the address families and scheduling before installing a cluster"
---

# Plan a cluster

This page is for an operator who is about to install the nodes of a new Kubernetes cluster on
chalkos-k8s images. It takes the decisions that shape the `Cluster` document every node gets and
the `Node` document of each control plane. A few of them are fixed once the cluster runs, so they
are made here, before the first install. At the end you have a `Cluster` document and a list of
control planes with their addresses.

The decisions lead to documents such as these, for three control planes behind a VIP:

```yaml title="cluster/endpoints.yaml"
apiVersion: chalkos.dev/v1alpha1
kind: Endpoint
metadata: {name: api}
spec:
  addresses: [192.0.2.10]
  ports:
    - {name: apiserver, port: 6443}
    - {name: chalkd, port: 50000}
```

```yaml title="cluster/cluster.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  # The VIP the control planes hold, so the endpoint outlives any one of them.
  endpoint: {endpointRef: {name: api, port: apiserver}}
  vip: {endpointRef: {name: api}}
  # Fixed once the cluster exists.
  ipFamilies: [ipv4]
  podCIDRs: {ipv4: 10.244.0.0/16}
  serviceCIDRs: {ipv4: 10.96.0.0/12}
  images:
    apiServer: registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773
    controllerManager: registry.k8s.io/kube-controller-manager:v1.37.3@sha256:93a91189c9d78dff3143362a1e475a3edd04e8f01b91e621f23fdac3dea7cf8d
    scheduler: registry.k8s.io/kube-scheduler:v1.37.3@sha256:baff652412202ea98dddc5caa2070800afb267374b3527b344105ae16689f933
    proxy: registry.k8s.io/kube-proxy:v1.37.3@sha256:bc290f252d4d1dbfd92dbfc66acf2d1f5a83855a0f3e2656e2acb0128dcfcea2
    etcd: registry.k8s.io/etcd:3.7.0-0@sha256:6ecefbe2510c4a30573a62a4d6dd175acf881ca67003fcd91849a16df7a724d5
    coredns: registry.k8s.io/coredns/coredns:v1.14.6@sha256:900f9c109f7a33545d3c811516e8376df9019147b750f5ce3e254468769176ea
    pause: registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4
    flannel: ghcr.io/flannel-io/flannel:v0.28.9@sha256:708a2c9c1cfbfe529d1dbb249cb7113af117f3ed26b5e3e4c8ee015e10555204
```

The references of `images` must suit the kubelet release of the nodes' image, which the image
directory names in `flavor-facts.json`. [Configure Kubernetes](configure.md) shows near its top how
to read it, and where to find a set of references that matches.

## Before you begin

You need the workstation that chalkos's
[Set up your workstation](https://chalkos.dev/operate/workstation/) describes: the repository with
the cluster files, the secrets file and the image directories. The cluster files give the
cluster `flavor: k8s`, and the nodes' files are laid out as
[Write a node's config](https://chalkos.dev/operate/node-config/) describes. Who may use the nodes
is on [Client files](https://chalkos.dev/operate/client-files/), and who may use the
Kubernetes API on [Bring up a cluster](bootstrap.md).

Know the machines: how many there are, which network segments they sit on and which addresses
they can keep.

## Choose one or three control planes

A control plane runs etcd, the API server, the controller-manager and the scheduler. Every
control plane is an etcd member, and etcd needs a majority of its voters to accept a write. The
number of control planes therefore decides how many machines the cluster can lose:

| Control planes | Survives the loss of | Upgrades and reboots |
| --- | --- | --- |
| 1 | none | etcd and the API server are down while the node reboots, so `chalkctl upgrade` and `chalkctl node reboot` of it need `--allow-disruption`. |
| 3 | one | One at a time, with no API downtime. |
| 5 | two | One at a time. Each member adds etcd write latency. |

Use three. One control plane suits a lab, or a cluster whose API may go away while the node
reboots. An even number adds no tolerance: two control planes need both for a majority, and four
tolerate the loss of one, like three. Two are less available than one, because etcd stops when
either of two machines fails, and chalkctl treats the reboot of either as disruptive, as it does
with any cluster of fewer than three etcd voters.

A node is a control plane when its `Node` document has `type: controlplane`, and a worker with
`type: worker`. The type is fixed once the node holds Kubernetes materials; a node of the other type
is a reinstall. [Run a highly available control plane](ha-control-plane.md) installs three.

## Choose the cluster endpoint

The cluster endpoint is where kubelets, kubeconfigs and joining control planes reach the API
server. An `Endpoint` document holds its addresses and named ports, and `spec.endpoint` of the
`Cluster` document references it and the API server's port. Workers also renew their node
certificates through it: chalkd on a worker connects to the endpoint on its `chalkd` port, 50000
when the `Endpoint` declares none, where a control plane's chalkd answers. Whatever the addresses
point at must reach both ports of a healthy control plane. `chalkctl status --endpoints` checks
every port of every address, as
[Check the endpoints](https://chalkos.dev/operate/status-and-logs/#check-the-endpoints) describes.

The URL that kubeconfigs and kubelets use names the `Endpoint`'s first address. To name the API
server by a DNS name instead, give the `Endpoint` a `host`:

```yaml title="cluster/endpoints.yaml"
apiVersion: chalkos.dev/v1alpha1
kind: Endpoint
metadata: {name: api}
spec:
  host: k8s.example.com
  addresses: [192.0.2.10]
  ports:
    - {name: apiserver, port: 6443}
    - {name: chalkd, port: 50000}
```

The kubeconfigs then name `https://k8s.example.com:6443`, and the API server's certificate holds
both `k8s.example.com` and `192.0.2.10`, so a client that connects by address also verifies it.
The kubeconfigs that name the host need it resolved: the admin kubeconfigs of
`chalkctl k8s kubeconfig`, and every node's kubelet and kube-proxy, so with a `host` every node
must resolve it. A joining control plane dials the endpoint's address and needs no DNS, and
`chalkctl status --endpoints` dials the addresses too.

The diagram shows the two ways to keep the endpoint reachable when a control plane fails.

```mermaid
flowchart LR
    clients["kubectl, kubelets, workers' chalkd"]
    clients -->|"6443 and 50000"| vip(["VIP"])
    vip --- holder["the control plane holding the VIP"]
    clients -->|"6443 and 50000"| lb["your load balancer"]
    lb --> cp1["cp1"]
    lb --> cp2["cp2"]
    lb --> cp3["cp3"]
```

Choose one:

- A VIP, whose addresses `spec.vip.endpointRef` takes from an `Endpoint`, usually the one
  `spec.endpoint` references, at most one address of each family. `k8s-vip.service` holds it on
  one healthy control plane at a time. With `spec.vip.mode: l2`, the default, the holder announces
  it with gratuitous ARP and unsolicited neighbour advertisements, so the control planes must share
  one layer-2 segment. Use it for machines in one rack or VLAN. With `spec.vip.mode: routed`, the
  holder adds the VIP as a host address, /32 or /128, and a routing daemon on each control plane
  announces it, such as the flavor's [BGP speaker](bgp.md), so the control planes may sit on
  different links. A routed VIP needs `vip.interface` in every control plane's `Node` document,
  the interface the VIP goes on; a control plane without it is refused with `the Cluster's VIP is
  routed, so a control plane needs vip.interface`. The endpoint's first address must be one of the
  VIPs; a node refuses another with `vip: the endpoint 192.0.2.11 is none of the virtual
  addresses`.
- A load balancer you run, for control planes in different segments. It forwards TCP ports 6443
  and 50000 to the control planes and passes TLS through, because clients authenticate with
  certificates. A balancer that forwards only 6443 leaves workers unable to renew their node
  certificates. Set no `spec.vip`, and give the `Endpoint` the balancer's address, with its name as
  `host` if clients use one.

When the holder crashes or loses its network, another control plane takes the VIP once the
holder's etcd lease of 10 seconds expires. [Kubernetes networking](../how-it-works/networking.md)
describes the election.

A single control plane can take the endpoint of its own address. Every kubeconfig names the
endpoint, so moving to a VIP later means issuing every kubeconfig again. A VIP from the start, even
on one control plane, keeps the endpoint when control planes join.

## Keep the control planes' addresses

Give every control plane a static address in a `Network` document of its own file, and the same
address as its `address` in the cluster files. A control plane's addresses are pinned on VAR
when it becomes an etcd member, and every later boot waits for exactly those addresses before it
starts etcd. Changing a control plane's address means taking it out of etcd and reinstalling it.
A `Network` document that matches the control plane's port by its MAC address keeps the address on
that port whatever the kernel names the interface.

Workers may take their address from DHCP. `spec.nodeIP.validSubnets` of the `Cluster` document then
picks it from the subnets you list, and a worker's own `Node` document may list subnets of its own.
The cluster files name such a worker by an address or name that stays.

## Choose the IP families and ranges

`spec.ipFamilies` lists the cluster's address families, the primary one first: `[ipv4]` by
default, `[ipv6]` for IPv6 alone, or `[ipv4, ipv6]` for dual stack. Each family has a pod range,
`podCIDRs`, and a service range, `serviceCIDRs`. The families, the ranges and the cluster DNS
addresses of `dnsIPs` are fixed once the cluster exists, because the certificates, etcd and the
ranges the control plane allocated were made for them. A node that holds Kubernetes materials
refuses a config that changes them, with a message such as:

```text
the config changes the cluster's podCIDRs from ipv4 10.244.0.0/16 to ipv4 10.245.0.0/16; they are fixed once the node holds Kubernetes materials, so keep them, or reinstall the node into a new cluster
```

A different choice later means a new cluster. Pick ranges that overlap none of your networks,
including the networks pods must reach. A dual-stack cluster names both families and a range of
each:

```yaml title="cluster/cluster.yaml"
apiVersion: k8s.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: default}
spec:
  endpoint: {endpointRef: {name: api, port: apiserver}}
  vip: {endpointRef: {name: api}}
  ipFamilies: [ipv4, ipv6]
  podCIDRs:
    ipv4: 10.244.0.0/16
    ipv6: fd00:10:244::/56
  serviceCIDRs:
    ipv4: 10.96.0.0/12
    ipv6: fd00:10:96::/112
  images:
    # The images block of the first example.
```

The `Endpoint` of a dual-stack cluster's VIP may hold one address of each family.
[Kubernetes networking](../how-it-works/networking.md) explains how nodes pick an address of each
family.

## Decide where workloads run

Each control plane registers with the taint `node-role.kubernetes.io/control-plane:NoSchedule`, so
only pods that tolerate it run there. A cluster of one to three machines without workers leaves the
taint off with `allowSchedulingOnControlPlanes: true`. Decide before the control planes get their
materials: every node of a cluster holds the same `Cluster` document, and a node that holds
materials refuses a change of the setting.
[Run workloads on control planes](configure.md#run-workloads-on-control-planes) shows the setting.

## Check that it worked

Put the `Cluster` and `Endpoint` documents into the files every node gets. Give each control plane
a `Node` document with `type: controlplane`, and each worker one with `type: worker`; `type` has no
default. Then check every node's config against its image. `chalkctl validate` reaches no node and
needs no secrets file:

```sh
chalkctl validate
```

It prints a line per node of the cluster files, which names the node's image and config version,
or the file, document and field that the image refuses. It also names each pair of nodes that hold
different values of a field every node of a cluster holds alike, such as the `Endpoint`'s
addresses. The nodes check the rest when the config reaches them, such as the VIP's addresses
against the endpoint, so a config that `chalkctl validate` passes can still be refused by
`chalkctl config apply`.

## What next

- [Install a node](https://chalkos.dev/operate/install/) on each machine.
- [Bring up a cluster](bootstrap.md) once the nodes are installed.
- [Configure Kubernetes](configure.md) for labels, taints, extra flags and add-ons.
- [Run a highly available control plane](ha-control-plane.md) for three control planes behind a
  VIP.
- [Add and remove nodes](https://chalkos.dev/operate/add-remove-nodes/) to add workers to a running
  cluster.
