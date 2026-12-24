---
title: "Storage and GPU workloads"
description: "Run Rook and Ceph CSI, KubeVirt, Longhorn and NVIDIA's GPU operator on chalkos-k8s nodes"
---

# Storage and GPU workloads

This page shows what chalkos-k8s images carry for workloads that need kernel modules or programs
of the host, such as Ceph CSI, KubeVirt, Longhorn and NVIDIA's GPU operator, and how to run them. A
node's kernel loads modules only from its image, and no container can load one, so the image must
carry the modules these workloads use. Each workload has a feature of the flavor that adds them,
which an option `chalkos.k8s.<feature>.enable` of the image's modules turns on or off. `ceph` and
`kubevirt` are on by default, so the images chalkos-k8s publishes carry them; `longhorn` and
`nvidia` are off. On the container platform all four are off by default, because a container node
runs on its host's kernel, which loads the modules; [Run a cluster in containers](../guides/containers.md)
describes that platform.

## Before you begin

You need:

- nodes installed with a chalkos-k8s image and joined to their cluster, as
  [Bring up a cluster](bootstrap.md) describes;
- for Longhorn, KubeVirt's PCI passthrough or NVIDIA's GPUs, an image flake of your own that builds
  the image with the feature, as chalkos's
  [Your first image flake](https://chalkos.dev/build/first-image/) describes;
- Helm, and the charts of the workloads you run.

An image flake builds a chalkos-k8s image with `chalkos.lib.mkImages` and the flavor's module,
`chalkos-k8s.nixosModules.k8s`. The features go into the image's `modules`:

```nix title="flake.nix"
images = chalkos.lib.mkImages {
  bootstrapCA = ./bootstrap-ca.pem;
  revision = self.rev or self.dirtyRev or null;
  images = [
    {
      name = "k8s-storage-metal";
      platform = "metal";
      modules = [
        chalkos-k8s.nixosModules.k8s
        {
          chalkos.k8s.version = "1.37";
          chalkos.k8s.longhorn.enable = true;
        }
      ];
    }
  ];
};
```

## Run Rook and Ceph CSI

`chalkos.k8s.ceph.enable` is on by default. The image loads the `rbd`, `ceph` and `nbd` modules at
boot, so ceph-csi, which checks `/sys/module` before it calls `modprobe`, finds them loaded. LVM
stays on for Rook's OSDs on encrypted or metadata devices. The image links the LVM commands that
`ceph-volume` runs in the host's mount namespace into `/usr/bin` and `/usr/sbin`, and LVM keeps its
metadata archives and backups in `/var/lib/lvm`. LVM on the node leaves out the RBD and NBD devices
mapped there, because a read from one can block while the Ceph cluster is degraded. `/lib/modules`
holds the image's module tree on every chalkos-k8s image, so the charts' `hostPath` mounts of it
work as they are.

Install Rook and Ceph CSI with their charts' default values. They need no values specific to
chalkos-k8s.

## Run KubeVirt

`chalkos.k8s.kubevirt.enable` is on by default. The image carries the KVM, vhost, VFIO and UIO
modules, and the kernel loads them when they are needed: KVM's by the CPU's features at boot, and
vhost's when a virtual machine opens `/dev/vhost-net`. Install KubeVirt with its operator's default
values.

`/dev/kvm` exists only on machines whose CPU offers hardware virtualisation. A node that is itself
a virtual machine needs nested virtualisation on its host; without it, the node has no `/dev/kvm`,
and KubeVirt runs virtual machines only with software emulation, which its `useEmulation` setting
turns on.

### Pass PCI devices through to virtual machines

PCI passthrough needs the IOMMU and the `vfio_pci` module, which binds the devices. No pod can load
`vfio_pci`, so the image loads it at boot when its modules set `chalkos.k8s.kubevirt.iommu`:

```nix
chalkos.k8s.kubevirt.iommu = true;
```

The option also adds `intel_iommu=on iommu=pt` to the kernel's command line. AMD's IOMMU is on
unless the command line turns it off, so it needs no parameter of its own. Turn on the IOMMU in the
machine's firmware as well, as VT-d on Intel or AMD-Vi on AMD.

## Run Longhorn

`chalkos.k8s.longhorn.enable` is off by default. Turn it on in the image's modules:

```nix
chalkos.k8s.longhorn.enable = true;
```

The image then carries what Longhorn's chart expects of a node:

- iscsid, which runs from boot, and `iscsiadm`. Longhorn finds the iscsid process and runs
  `iscsiadm` in its namespaces, which are the host's. iscsiadm's database lives in
  `/var/lib/iscsi`, and each node writes its initiator name there on its first boot.
- The NFS client, `mount.nfs`, for Longhorn's RWX volumes. Longhorn's CSI plugin mounts them with
  NFSv4.1 by running `mount` in the host's namespaces.
- Links for `iscsiadm`, `fstrim`, `cryptsetup`, `dmsetup` and `mount` in `/usr/bin` and
  `/usr/sbin`, where Longhorn finds them in the host's mount namespace. `chalkos.k8s.hostTools`
  holds these links, and an image's modules may add programs of their own to it.
- The `iscsi_tcp` and `dm_crypt` modules, loaded at boot, as Longhorn's node check expects
  `dm_crypt` to be loaded.

Give Longhorn's replicas a disk of their own with a Volume mounted on `/var/lib/longhorn`, the
chart's default data path, as chalkos's
[Add storage volumes](https://chalkos.dev/operate/storage-volumes/#put-a-volume-on-a-disk-of-its-own)
shows. A Volume mounted elsewhere needs the chart's `defaultSettings.defaultDataPath` set to its
mount point. Without a Volume, Longhorn keeps its replicas on VAR. Install Longhorn with its
chart's default values otherwise.

The NFS client mounts NFSv4 alone. The image carries no `rpc.statd`, which NFSv3's locks need.

### Run Longhorn's V2 data engine

The V2 data engine runs on SPDK, which needs huge pages and the `vfio_pci`, `uio_pci_generic` and
`nvme_tcp` modules. The `kubevirt` feature carries the VFIO and UIO modules, so keep it on.
Longhorn's node check expects the three modules to be loaded, and no pod can load a module, so
load them at boot and reserve the 2 MiB huge pages the chart's `dataEngineMemorySize` asks for,
2048 MiB by default, in the image's modules:

```nix
boot.kernelModules = [
  "vfio_pci"
  "uio_pci_generic"
  "nvme_tcp"
];
boot.kernelParams = [
  "hugepagesz=2M"
  "hugepages=1024"
];
```

Then set the chart's `defaultSettings.v2DataEngine` to `true`.

## Run NVIDIA's GPU operator

`chalkos.k8s.nvidia.enable` is off by default. NVIDIA's driver is unfree, so chalkos-k8s publishes
no GPU image: build your own, with the feature on and the driver's packages allowed in the image's
nixpkgs:

```nix
nixpkgs.config.allowUnfreePredicate = p: lib.elem (lib.getName p) [
  "nvidia-x11"
  "nvidia-settings"
];
chalkos.k8s.nvidia.enable = true;
```

An image that turns the feature on without the allowance fails to evaluate with
`chalkos.k8s.nvidia needs NVIDIA's unfree packages ...`, which names the packages to allow and
gives the `allowUnfreePredicate` that allows them.

The image carries NVIDIA's open kernel modules, which GPUs from Turing on run. GPUs before Turing
need the proprietary modules, which are unfree as well, and which
`chalkos.k8s.nvidia.kernelModuleType` selects:

```nix
chalkos.k8s.nvidia = {
  enable = true;
  kernelModuleType = "proprietary";
};
```

Both are built against the image's kernel. NixOS's binary cache holds no unfree packages, so the
image's build compiles the proprietary modules itself. With the feature on, the image:

- loads `nvidia`, `nvidia_uvm`, `nvidia_modeset` and `nvidia_drm` at boot, keeps `nouveau` from
  loading and carries NVIDIA's GSP firmware;
- writes the CDI specification of the node's GPUs to `/var/run/cdi/nvidia.yaml` at boot, with
  `nvidia-ctk cdi generate`, in `k8s-nvidia-cdi.service`;
- gives containerd the runtime handler `nvidia`, which runs `nvidia-container-runtime` in CDI
  mode;
- keeps `nvidia-smi` and the driver's compute, utility and video libraries in
  `/usr/local/nvidia`, the driver root the operator mounts into its containers. The libraries of
  the graphics and display capabilities are left out.

`chalkos.k8s.nvidia.package` selects the driver, the stable driver of the image's kernel packages
by default. The driver adds to the image's store, so an image with other large software may need a
larger [`chalkos.disk.storeSize`](https://chalkos.dev/reference/image-options/#chalkosdiskstoresize),
as chalkos's [Add software](https://chalkos.dev/build/add-software/) describes.

Install the operator with the driver and the toolkit left to the image:

```console
$ helm repo add nvidia https://helm.ngc.nvidia.com/nvidia
$ helm install gpu-operator nvidia/gpu-operator \
    --namespace gpu-operator --create-namespace \
    --set driver.enabled=false \
    --set toolkit.enabled=false \
    --set cdi.enabled=true \
    --set hostPaths.driverInstallDir=/usr/local/nvidia
```

The operator creates the RuntimeClass `nvidia`, whose handler is the image's runtime handler of
that name. Pods that set `runtimeClassName: nvidia` and request `nvidia.com/gpu` get the GPUs.

chalkos-k8s's checks evaluate an image with the feature on, but build no driver and run no GPU. On
the first GPU node, check that the modules load, that `/dev/nvidia*` exist, that
`/var/run/cdi/nvidia.yaml` lists the GPUs and that a pod with `runtimeClassName: nvidia` runs
`nvidia-smi`.

## Leave a workload's modules out of an image

An image's modules may set `chalkos.k8s.ceph.enable` or `chalkos.k8s.kubevirt.enable` to `false`.
Without `ceph`, the image loads no Ceph modules at boot, and ceph-csi cannot load them itself, as
no pod can load a module. Without `kubevirt`, the image carries no KVM, vhost, VFIO or UIO modules,
which keeps the module tree of nodes that run no virtual machines smaller.

## What next

- chalkos's [Security model](https://chalkos.dev/how-it-works/node/security/#kernel-modules-load-from-the-image-alone)
  explains why pods cannot load modules.
- [How Kubernetes runs on a node](../how-it-works/overview.md) describes `/lib/modules`, the host
  tools and containerd's runtime handlers.
- [Upgrade Kubernetes](upgrade-kubernetes.md) rolls a new image out to the cluster's nodes.
