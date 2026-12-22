# The flavor on chalkos's container platform. Its nodes are privileged containers on their host's
# kernel, like kind's nodes, for tests and labs.
#
# The host loads the kernel modules and sets the kernel-wide sysctls that the image sets on other
# platforms (node.nix). Features that need kernel modules of their own are off by default. The
# image's flavor facts record the platform, so that the kubelet and kube-proxy do not change the
# host's kernel-wide settings (pkg/kubernetes).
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
