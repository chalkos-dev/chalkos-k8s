---
title: "chalkos-k8s"
description: "chalkos-k8s, the Kubernetes flavor of chalkos: what it adds to a node, its images and where to start"
---

# chalkos-k8s

chalkos-k8s is the Kubernetes flavor of [chalkos](https://chalkos.dev/). An image whose modules
list `chalkos-k8s.nixosModules.k8s` makes its nodes Kubernetes nodes: they run containerd, the
kubelet and, on a control plane, etcd and the control plane's static pods, and they accept the
kinds of `k8s.chalkos.dev/v1alpha1`. A Kubernetes node installs, upgrades and recovers like any
chalkos node, as [Operate nodes](https://chalkos.dev/operate/) describes.

chalkos-k8s publishes one image per Kubernetes minor release and platform, such as `k8s-1-37-kvm`,
`k8s-1-37-metal` and `k8s-1-37-container`, to `ghcr.io/chalkos-dev/chalkos-k8s`. A container
image runs nodes as Docker containers for tests and labs, as
[Run a cluster in containers](guides/containers.md) describes. The flavor's operations run as
`chalkctl k8s <operation>`, such as `chalkctl k8s kubeconfig`, which writes an admin kubeconfig.

From v0.16.0 on, each published image covers x86-64 and arm64 under one tag and digest. These images
need chalkctl v0.40.0 or later. The images of earlier releases are for x86-64 only. A machine gets
the x86-64 image unless the cluster files set
[`architecture: arm64`](https://chalkos.dev/reference/cluster-files/#architecture) on it or its
MachinePool. CI verifies the arm64 images of the newest minor, but no test boots them. chalkos
publishes its installer for x86-64 only, so build the installer of arm64 machines yourself on an
arm64 builder, with [`system`](https://chalkos.dev/reference/mkimages/#system) set to
`aarch64-linux`.

## Where to start

The [quick start](get-started/quick-start.md) runs a control plane and a worker as virtual
machines on one Linux machine, from the template `lab`. [Operate](k8s/index.md) then takes a
cluster from its plan to its upgrades:

1. [Plan a cluster](k8s/plan.md) chooses its control planes, addresses and images.
2. [Configure Kubernetes](k8s/configure.md) writes its `Cluster`, `Node` and `Addon` documents.
3. [Bring up a cluster](k8s/bootstrap.md) bootstraps it and joins its nodes, and
   [Get kubeconfigs](k8s/kubeconfig.md) gives you access to its API.
4. [Run a highly available control plane](k8s/ha-control-plane.md) adds control planes and a VIP.
5. [Upgrade Kubernetes](k8s/upgrade-kubernetes.md) moves the cluster to a new release.

The guides build whole clusters: the [home lab](guides/home-lab.md) of a router and three nodes
as virtual machines, the same lab [without internet access](guides/home-lab-air-gap.md), a
[cluster on real machines](guides/cluster-on-machines.md), an
[air-gapped cluster](guides/air-gapped.md) and a
[cluster in Docker or containerlab containers](guides/containers.md). The chalkos controller's site runs a
[cluster on KubeVirt](https://controller.chalkos.dev/guides/kubevirt/).
[Write a BGP extension](extend/bgp-extension.md) builds an image with a routing daemon of your
own. [How it works](how-it-works/overview.md) explains what runs on a node and why, and the
[reference](reference/kinds.md) lists every kind and operation.
