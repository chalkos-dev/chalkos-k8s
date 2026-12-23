---
title: "Run a cluster on KubeVirt"
description: "The guide to a chalkos-k8s cluster of KubeVirt virtual machines that the chalkos controller provisions lives on the controller's site"
---

# Run a cluster on KubeVirt

The [chalkos controller](https://controller.chalkos.dev/) runs chalkos clusters from Kubernetes
objects in a management cluster. With KubeVirt, it makes one virtual machine per node, boots each
from a published chalkos-k8s image, installs it and brings the cluster up. Most of the steps
install and drive the controller, so the guide lives on the controller's site:
[Run a chalkos-k8s cluster on KubeVirt](https://controller.chalkos.dev/guides/kubevirt/). The
published images of v0.16.0 and later need chalkos-controller v0.9.1 or later.

[Get a kubeconfig from the chalkos controller](../k8s/kubeconfig.md#get-a-kubeconfig-from-the-chalkos-controller)
shows the `Operation` that writes the cluster's kubeconfig into a Secret.
