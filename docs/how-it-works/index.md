---
title: "How it works"
description: "How chalkos-k8s works: a course on the flavor for new contributors, and the pages that explain each mechanism in full"
---

# How it works

These pages are for operators and contributors who want the mechanism behind a task. They explain
how the flavor turns a chalkos node into a Kubernetes node, how a cluster comes up, and how it is
secured and upgraded.

The section has two kinds of pages. The course teaches the mechanisms in order, one chapter at a
time. The pages under [Mechanisms](#mechanisms) are the full account of each mechanism: the
course assigns them as reading, and each one stands alone.

## The course

The course teaches how a flavor is built, with Kubernetes as the flavor. It builds on
[the chalkos course](https://chalkos.dev/how-it-works/#the-course), which covers chalkos itself,
and assumes a reader who has run a Kubernetes cluster. The landing page of the chalkos course
describes a chapter's structure and the three kinds of homework.

The homework needs a checkout of chalkos-k8s and Nix, and no virtual machine. It runs against
simulated nodes, the repository's Go tests and evaluations of an image.

The course has seven chapters, to read in this order. Each one builds on the chapters before it.

1. [A flavor's anatomy](course/a-flavors-anatomy.md): what the flavor puts on each extension
   point of chalkos, and why chalkd knows nothing of Kubernetes.
2. [From seven kinds to a running kubelet](course/from-seven-kinds-to-a-running-kubelet.md): the
   way from a node's documents to the files its kubelet starts from.
3. [Bringing up a control plane](course/bringing-up-a-control-plane.md): the bootstrap, the
   joins to etcd, the workers and the add-ons.
4. [Certificates and kubeconfigs](course/certificates-and-kubeconfigs.md): the Kubernetes CAs and
   keys, and which node holds which.
5. [Addresses, the VIP and pod traffic](course/addresses-the-vip-and-pod-traffic.md): node
   addresses, the VIP, flannel and the firewall.
6. [Upgrades behind quorum](course/upgrades-behind-quorum.md): the plan hook, the version skew,
   the order of the nodes and the drains.
7. [The agent, the hooks and operations](course/the-agent-the-hooks-and-operations.md): the Go
   programs of the flavor and what calls each.

Three deep dives go one level below a chapter. They are optional, and each one stands alone once
its chapters are read:

- [The cluster registry and the air gap](course/the-cluster-registry-and-the-air-gap.md), after
  chapter 2: how the control planes serve images, and how a cluster comes up without the
  internet.
- [The BGP extension](course/the-bgp-extension.md), after chapter 5: how a node announces
  addresses with chalkos-router's FRR, and how an image extends that.
- [Rotating the Kubernetes CAs](course/rotating-the-kubernetes-cas.md), after chapters 4 and 7:
  how one rotation replaces the four CAs phase by phase, and what its finish waits for.

## Mechanisms

Each page explains one mechanism in full, and ends with its limits.

- [Kubernetes on a node](overview.md): the units, the agent and the hooks, the materials, the
  seven kinds and the node's registries.
- [The control plane](control-plane.md): the static pods, the bring-up, the joins and the
  add-ons.
- [Networking](networking.md): node addresses, the VIP, flannel, the firewall and BGP.
- [Certificates](certificates.md): the CAs and keys, the materials of each node type, rotation
  and revocation.
- [Upgrades](upgrades.md): the plan hook, the rollout through config, the order of the nodes and
  the drains.
