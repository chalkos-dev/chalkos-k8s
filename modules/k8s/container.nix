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
}
