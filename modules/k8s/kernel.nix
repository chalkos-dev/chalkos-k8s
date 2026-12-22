# Kernel modules for Kubernetes, in addition to the base groups of every image. Those already cover
# netfilter, bridges, queueing disciplines, overlayfs, tunnels and virtual devices. SCTP is for SCTP
# services, Open vSwitch for pod networks that use it. The kubevirt and nvidia features add their
# own groups.
{
  lib,
  pkgs,
  ...
}:
{
  chalkos.kernel.groups.kubernetes.directories = [
    "net/sctp"
    "net/openvswitch"
  ];
  # Modules for KubeVirt's virtual machines: KVM (built in on arm64), vhost for network and vsock,
  # VFIO and UIO for devices passed through. The kubevirt feature adds this group. The kernel loads
  # the modules on demand: KVM's by the CPU's features, vhost's when /dev/vhost-net is opened.
  chalkos.kernel.groups.kubevirt.directories =
    lib.optional pkgs.stdenv.hostPlatform.isx86_64 "arch/x86/kvm"
    ++ [
      "drivers/vhost"
      "drivers/vfio"
      "drivers/uio"
    ];
  # GPUs, accelerators and their display drivers. The nvidia feature adds this group.
  chalkos.kernel.groups.gpu.directories = [
    "drivers/gpu"
    "drivers/accel"
    "drivers/video"
  ];
  chalkos.kernel.moduleGroups = [ "kubernetes" ];
}
