# Host support for Ceph CSI and Rook. The rbd, ceph and nbd modules load at boot, because ceph-csi
# looks for them in /sys/module before it tries modprobe. LVM stays in the image for Rook's OSDs on
# encrypted or metadata devices.
{
  config,
  lib,
  ...
}:
{
  options.chalkos.k8s.ceph.enable = lib.mkOption {
    type = lib.types.bool;
    default = true;
    description = "Whether the image carries what Ceph CSI and Rook need of the host: the `rbd`, `ceph` and `nbd` kernel modules, loaded at boot, and LVM for Rook's OSDs.";
  };

  config = lib.mkIf config.chalkos.k8s.ceph.enable {
    boot.kernelModules = [
      "rbd"
      "ceph"
      "nbd"
    ];
    services.lvm.enable = true;
  };
}
