# Host support for Ceph CSI and Rook. The rbd, ceph and nbd modules load at boot, because ceph-csi
# looks for them in /sys/module before it tries modprobe. LVM stays in the image for Rook's OSDs on
# encrypted or metadata devices.
{
  config,
  lib,
  pkgs,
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

    # LVM archives a volume group's metadata before it creates the first logical volume. Its default
    # directories are on the read-only /etc.
    #
    # LVM must not scan the Ceph block devices mapped on the node. A read from one can block while
    # the cluster is degraded, and a hanging lvs keeps Rook from preparing the OSD that would
    # recover it. Rook sets such a filter in its container, where the commands it runs on the host
    # do not read it.
    environment.etc."lvm/lvm.conf".text = ''
      backup {
        archive_dir = "/var/lib/lvm/archive"
        backup_dir = "/var/lib/lvm/backup"
      }
      devices {
        global_filter = [ "r|^/dev/rbd.*|", "r|^/dev/nbd.*|", "a|.*|" ]
      }
    '';
    systemd.tmpfiles.rules = [ "d /var/lib/lvm 0700 root root -" ];

    # ceph-volume runs LVM through nsenter. The host's system profile is
    # outside the container's search path, even with LVM enabled.
    chalkos.k8s.hostTools = lib.genAttrs [
      "pvchange"
      "pvcreate"
      "pvremove"
      "pvs"
      "pvscan"
      "vgcreate"
      "vgextend"
      "vgreduce"
      "vgremove"
      "vgs"
      "lvchange"
      "lvcreate"
      "lvremove"
      "lvs"
    ] (name: "${lib.getBin pkgs.lvm2}/bin/${name}");
  };
}
