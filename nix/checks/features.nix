# The check features. It evaluates three images and compares what the features add with the expected
# result: one with all storage and GPU features on, one with them off and without flannel,
# kube-proxy and the cluster registry, and one for the container platform. There, features that need
# kernel modules must be off, and the flavor facts must record the platform.
#
# Each image's whole system is evaluated, so the container image's assertion runs too: it may only
# set sysctls of the network namespace. Nothing is built. The image with the features has to allow
# the unfree NVIDIA driver.
#
# hardening.nix checks the units of the same images, which together have every unit of the flavor.
{
  pkgs,
  chalkos,
  k8s,
  # The flake's source, for hardening.nix.
  outPath,
}:
let
  inherit (pkgs) lib;
  images = chalkos.lib.mkImages {
    images = [
      {
        name = "k8s-features-on";
        platform = "kvm";
        modules = [
          k8s
          {
            chalkos.k8s = {
              longhorn.enable = true;
              nvidia.enable = true;
              kubevirt.iommu = true;
            };
            nixpkgs.config.allowUnfreePredicate =
              p:
              lib.elem (lib.getName p) [
                "nvidia-x11"
                "nvidia-settings"
              ];
          }
        ];
      }
      {
        name = "k8s-features-off";
        platform = "kvm";
        modules = [
          k8s
          {
            chalkos.k8s = {
              ceph.enable = false;
              cni.provider = "none";
              kubeProxy.enable = false;
              kubevirt.enable = false;
              registry.enable = false;
            };
          }
        ];
      }
      {
        name = "k8s-features-container";
        platform = "container";
        modules = [ k8s ];
      }
    ];
  };
  nixos = chalkos.lib.nixosOf images;
  # Which features are present in an image's config.
  summary =
    config:
    let
      has = m: lib.elem m config.boot.kernelModules;
    in
    {
      ceph = has "rbd" && config.services.lvm.enable;
      cephVolume =
        config.chalkos.usr.links ? "bin/pvs"
        && config.chalkos.usr.links ? "sbin/vgcreate"
        && lib.hasInfix "/dev/rbd" (config.environment.etc."lvm/lvm.conf".text or "");
      kubeProxy = config.chalkos.kinds.Cluster.spec.images ? proxy;
      kubevirt = lib.elem "kubevirt" config.chalkos.kernel.moduleGroups;
      iommu = lib.elem "intel_iommu=on" config.boot.kernelParams && has "vfio_pci";
      longhorn = config.systemd.services ? iscsid && config.chalkos.usr.links ? "sbin/iscsiadm";
      nvidia =
        has "nvidia"
        && lib.elem "gpu" config.chalkos.kernel.moduleGroups
        && config.chalkos.usr.links ? "local/nvidia"
        && config.systemd.services ? k8s-nvidia-cdi
        && config.chalkos.k8s.containerd.runtimes ? nvidia;
      kubernetesGroup = lib.elem "kubernetes" config.chalkos.kernel.moduleGroups;
      container = config.chalkos.flavorFacts.container or false;
      clusterRegistry = config.chalkos.kinds ? ClusterRegistry;
      # Whether containerd can present the node's certificate to a registry. A Registry with
      # clientCertificate: cluster asks for that on images without the cluster registry too.
      registryClientCertificate = lib.elem "node" (
        config.chalkos.secrets.grantTo."k8s-registry-mirrors.service" or [ ]
      );
    };
  want = {
    k8s-features-on = {
      ceph = true;
      cephVolume = true;
      kubeProxy = true;
      kubevirt = true;
      iommu = true;
      longhorn = true;
      nvidia = true;
      kubernetesGroup = true;
      container = false;
      clusterRegistry = true;
      registryClientCertificate = true;
    };
    k8s-features-off = {
      ceph = false;
      cephVolume = false;
      kubeProxy = false;
      kubevirt = false;
      iommu = false;
      longhorn = false;
      nvidia = false;
      kubernetesGroup = true;
      container = false;
      clusterRegistry = false;
      registryClientCertificate = true;
    };
    k8s-features-container = {
      ceph = false;
      cephVolume = false;
      kubeProxy = true;
      kubevirt = false;
      iommu = false;
      longhorn = false;
      nvidia = false;
      kubernetesGroup = true;
      container = true;
      clusterRegistry = true;
      registryClientCertificate = true;
    };
  };
  got = lib.mapAttrs (name: _: summary nixos.${name}.config) want;
in
{
  features =
    assert lib.all (n: nixos.${n}.config.system.build.toplevel.drvPath != "") (lib.attrNames want);
    assert lib.assertMsg (got == want)
      "the features add other parts than they should: got ${builtins.toJSON got}, want ${builtins.toJSON want}";
    pkgs.runCommand "chalkos-k8s-features" { } "touch $out";
}
// import ./hardening.nix { inherit pkgs outPath nixos; }
