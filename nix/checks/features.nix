# The check features: the storage and GPU features of an image that turns them all on, of one
# that turns them all off, and of the container platform's, which turns those that need kernel
# modules of their own off and records the platform in its flavor facts, against what each
# feature adds to the image, at evaluation; each image's system evaluates whole, the container
# image's with its assertion that it sets the network namespace's sysctls alone. The NVIDIA
# driver is unfree, so the image with the features allows it; nothing builds it.
{
  pkgs,
  chalkos,
  k8s,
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
              kubevirt.enable = false;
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
  # What the features add, by feature, of an image's config.
  summary =
    config:
    let
      has = m: lib.elem m config.boot.kernelModules;
    in
    {
      ceph = has "rbd" && config.services.lvm.enable;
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
    };
  want = {
    k8s-features-on = {
      ceph = true;
      kubevirt = true;
      iommu = true;
      longhorn = true;
      nvidia = true;
      kubernetesGroup = true;
      container = false;
    };
    k8s-features-off = {
      ceph = false;
      kubevirt = false;
      iommu = false;
      longhorn = false;
      nvidia = false;
      kubernetesGroup = true;
      container = false;
    };
    k8s-features-container = {
      ceph = false;
      kubevirt = false;
      iommu = false;
      longhorn = false;
      nvidia = false;
      kubernetesGroup = true;
      container = true;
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
