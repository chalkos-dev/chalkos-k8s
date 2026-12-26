---
title: "Image options"
description: "The options chalkos.k8s.* of an image that imports chalkos-k8s.nixosModules.k8s: the Kubernetes release, the CNI and the features"
---

# Image options

An image that imports `chalkos-k8s.nixosModules.k8s` takes these options in its modules, beside
chalkos's own, which [chalkos's image options](https://chalkos.dev/reference/image-options/)
list. A feature's option, such as `chalkos.k8s.bgp.enable`, adds or leaves out the feature's
programs, units and kinds; an image without a feature refuses its kinds. This page is generated
from the options' declarations.

| Option | Type | Default | Description |
| --- | --- | --- | --- |
| `chalkos.k8s.bgp.enable` | boolean | `true` | Whether the image runs BGP: the kinds `BGPSpeaker` and `BGPPeer`, and FRR, which runs BGP and BFD on the nodes whose config holds a `BGPSpeaker`. |
| `chalkos.k8s.ceph.enable` | boolean | `true` | Whether the image carries what Ceph CSI and Rook need of the host: the `rbd`, `ceph` and `nbd` kernel modules, loaded at boot, and LVM for Rook's OSDs. |
| `chalkos.k8s.cni.daemonSets` | list of string matching the pattern [a-z0-9-]+/[a-z0-9.-]+ | `[ ]` | DaemonSets of the cluster's own CNI, as `namespace/name`. After a reboot, a run goes on to the next node only once their pods on the rebooted node are Ready. Each DaemonSet must run a pod on every node with this image. Otherwise the run stops at a node without one and leaves it cordoned. |
| `chalkos.k8s.cni.plugins` | list of (one of "dhcp", "host-local", "static", "bridge", "dummy", "host-device", "ipvlan", "loopback", "macvlan", "ptp", "tap", "vlan", "bandwidth", "firewall", "portmap", "sbr", "tuning", "vrf") | `[ ]` | CNI reference plugins the image ships, in containerd's plugin directory. With `flannel` they are bridge, host-local, loopback and portmap, which its network runs, besides flannel's own plugin; with `none` every reference plugin nixpkgs builds, since the cluster's own network may use any. Definitions add to these; `lib.mkForce` replaces them. containerd searches `/opt/cni/bin`, where CNI DaemonSets install their plugins, before this directory, so a DaemonSet's plugin of the same name wins.  |
| `chalkos.k8s.cni.provider` | one of "flannel", "none" | `"flannel"` | CNI of the cluster: `flannel`, whose settings the kind Flannel holds, or `none` for a CNI the cluster's add-ons install. |
| `chalkos.k8s.containerd.allowMacAdmin` | boolean | `false` | Whether privileged containers may hold `CAP_MAC_ADMIN`, as the Security Profiles Operator needs. With it, such a container can switch the module policy to permissive, which `chalkctl status` then reports as tampered. No container ever holds `CAP_SYS_MODULE`: the kernel loads the modules pods need, on demand or at boot.  |
| `chalkos.k8s.containerd.runtimes` | attribute set of (submodule) | `{ }` | containerd's runtime handlers besides `runc`, by name, which a RuntimeClass's `handler` names. They are part of containerd's read-only config, built with the image.  |
| `chalkos.k8s.containerd.runtimes.<name>.options` | TOML value | `{ }` | The handler's options, as containerd's CRI plugin takes them. |
| `chalkos.k8s.containerd.runtimes.<name>.runtimeType` | string | `"io.containerd.runc.v2"` | containerd's runtime type of the handler. |
| `chalkos.k8s.hostTools` | attribute set of absolute path | `{ }` | Programs of the image, by name, that the image links into `/usr/bin` and `/usr/sbin`, where workloads find them when they run them in the host's mount namespace through `nsenter`, as Longhorn runs `fstrim`. Empty by default; features add theirs.  |
| `chalkos.k8s.kubeProxy.enable` | boolean | `true` | Whether the control planes apply kube-proxy. Turn it off for a cluster whose CNI routes Services itself, such as Cilium with its kube-proxy replacement; flannel does not. Every image of the cluster, the workers' too, needs the same setting: an image with kube-proxy requires `images.proxy` in the `Cluster` document, and one without it refuses the field. The control planes do not delete a kube-proxy that already runs. |
| `chalkos.k8s.kubevirt.enable` | boolean | `true` | Whether the image carries the kernel modules of KubeVirt's virtual machines, KVM, vhost, VFIO and UIO, loaded on demand. |
| `chalkos.k8s.kubevirt.iommu` | boolean | `false` | Whether the kernel turns the IOMMU on in passthrough mode and loads `vfio_pci` at boot, as KubeVirt needs to pass PCI devices through to virtual machines. AMD's IOMMU is on unless the kernel's command line turns it off; this adds `intel_iommu=on iommu=pt`. Only with `chalkos.k8s.kubevirt.enable`.  |
| `chalkos.k8s.longhorn.enable` | boolean | `false` | Whether the image carries what Longhorn runs on the host: iscsid and iscsiadm, the NFS client, the `iscsi_tcp` and `dm_crypt` kernel modules, loaded at boot, and links for `iscsiadm`, `fstrim`, `cryptsetup`, `dmsetup` and `mount` in `/usr/bin` and `/usr/sbin`. |
| `chalkos.k8s.nvidia.enable` | boolean | `false` | Whether the image carries NVIDIA's GPU driver, loaded at boot, with its firmware, containerd's runtime handler `nvidia`, a CDI specification of the node's GPUs written at boot and the driver's programs and libraries in `/usr/local/nvidia`, for NVIDIA's GPU operator with the driver and the toolkit on the host. The driver is unfree: the image's nixpkgs must allow it. |
| `chalkos.k8s.nvidia.kernelModuleType` | one of "open", "proprietary" | `"open"` | Which of NVIDIA's kernel modules the image carries: `open`, NVIDIA's open modules, which GPUs from Turing on run, or `proprietary`, which GPUs before Turing need. Only with `chalkos.k8s.nvidia.enable`.  |
| `chalkos.k8s.nvidia.package` | package | `config.boot.kernelPackages.nvidiaPackages.stable` | NVIDIA's driver, of the image's kernel packages, whose kernel modules, firmware, programs and libraries the image carries. Only with `chalkos.k8s.nvidia.enable`.  |
| `chalkos.k8s.nvidia.runtime` | absolute path | nvidia-container-runtime of `pkgs.nvidia-container-toolkit` | NVIDIA's container runtime, which containerd's runtime handler `nvidia` runs as its BinaryName. Only with `chalkos.k8s.nvidia.enable`. |
| `chalkos.k8s.package` | package | the kubelet of the release `chalkos.k8s.version` selects | The kubelet of the image's Kubernetes release, built from its source, whose version the image's flavor facts name. |
| `chalkos.k8s.registry.enable` | boolean | `true` | Whether the image carries the cluster registry: the kind `ClusterRegistry` and `chalkos-k8s-registry`, which the nodes its endpoints name serve and every node's containerd pulls the mirrored hosts' images from first. |
| `chalkos.k8s.version` | one of "1.35", "1.36", "1.37" | `"1.37"` | Minor release of Kubernetes the image is for, one of releases.nix, the newest by default; it selects `chalkos.k8s.package`. |
