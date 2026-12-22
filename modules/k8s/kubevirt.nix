# KubeVirt's kernel modules, loaded on demand. kubevirt.iommu turns on the IOMMU for devices passed
# through to virtual machines and loads vfio_pci, which binds them. It has to load at boot, because
# containers have no CAP_SYS_MODULE and so no pod can load it.
{
  config,
  lib,
  ...
}:
let
  cfg = config.chalkos.k8s.kubevirt;
in
{
  options.chalkos.k8s.kubevirt = {
    enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "Whether the image carries the kernel modules of KubeVirt's virtual machines, KVM, vhost, VFIO and UIO, loaded on demand.";
    };
    iommu = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = ''
        Whether the kernel turns the IOMMU on in passthrough mode and loads `vfio_pci` at boot, as
        KubeVirt needs to pass PCI devices through to virtual machines. AMD's IOMMU is on unless
        the kernel's command line turns it off; this adds `intel_iommu=on iommu=pt`. Only with
        `chalkos.k8s.kubevirt.enable`.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    chalkos.kernel.moduleGroups = [ "kubevirt" ];
    boot.kernelParams = lib.mkIf cfg.iommu [
      "intel_iommu=on"
      "iommu=pt"
    ];
    boot.kernelModules = lib.mkIf cfg.iommu [ "vfio_pci" ];
  };
}
