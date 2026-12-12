# The flavor on chalkos's container platform, whose nodes run as privileged containers on their
# host's kernel, as kind's nodes do, for tests and labs. The host loads the kernel modules and
# holds the kernel-wide sysctls the image sets on other platforms (node.nix), and the features
# that need kernel modules of their own are off unless the image turns them on. The image's flavor facts record the platform, so the kubelet
# and kube-proxy leave the host's kernel-wide settings alone (pkg/kubernetes).
{
  config,
  lib,
  ...
}:
lib.mkIf (config.chalkos.platform.name == "container") {
  chalkos.k8s = {
    ceph.enable = lib.mkDefault false;
    kubevirt.enable = lib.mkDefault false;
    longhorn.enable = lib.mkDefault false;
    nvidia.enable = lib.mkDefault false;
  };

  chalkos.flavorFacts.container = true;

  # chalkos's container platform module will take the two settings below over; they go with the
  # bump of chalkos that brings it.
  #
  # Docker configures eth0, which the node leaves unmanaged, before the container starts. With no
  # link of its own to wait for, systemd-networkd-wait-online would fail after its timeout and
  # hold the kubelet's start back until then; k8s-prepare waits for the node's addresses itself.
  systemd.network.wait-online.enable = false;

  # containerlab runs its nodes with a writable root, where systemd-machine-id-commit tries to
  # write the machine ID that container-init mounts from STATE, fails and leaves a failed unit.
  systemd.suppressedSystemUnits = [ "systemd-machine-id-commit.service" ];
}
