# What Longhorn needs on the host:
#
# - iscsid, started at boot, and iscsiadm, which Longhorn runs in the namespaces of the process
#   named iscsid,
# - the NFS client for RWX volumes, which Longhorn's CSI plugin mounts in the host's namespaces,
# - links for the other host tools it runs there.
#
# open-iscsi and nfs-utils are copies with only the programs. They leave out the shell and Python
# scripts of the original packages and do not reference them.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  # iscsiadm's database. It expects it in /etc/iscsi, which is read-only, so that path links here on
  # VAR.
  db = "/var/lib/iscsi";
  dbDirs = [
    "ifaces"
    "isns"
    "nodes"
    "send_targets"
    "static"
  ];
  # The node's initiator name. Every node boots the same image, so the name is made on the first
  # boot, from that boot's machine ID.
  initiatorName = "${db}/initiatorname.iscsi";
  iscsi = pkgs.chalkos.trimPackage {
    pname = "open-iscsi-chalkos";
    from = pkgs.openiscsi;
    keep = [
      "iscsiadm"
      "iscsid"
    ];
    libs = [ "libopeniscsiusr.so*" ];
    # iscsid needs libsystemd only for sd_notify and its socket. Use the library from systemdLibs,
    # which is in the image anyway; nixpkgs's full systemd is not.
    relink = [
      {
        from = pkgs.systemd;
        to = lib.getLib pkgs.systemdLibs;
      }
    ];
    fix = "install -Dm644 ${pkgs.openiscsi}/etc/iscsi/iscsid.conf $out/etc/iscsi/iscsid.conf";
  };
  # mount.nfs refers to start-statd, a shell script that starts rpc.statd for NFSv3 locks. The copy
  # leaves it out, because Longhorn mounts RWX volumes with NFSv4.1, which needs no statd.
  nfs = pkgs.chalkos.trimPackage {
    pname = "nfs-utils-chalkos";
    from = pkgs.nfs-utils;
    keep = [ "mount.nfs" ];
    fix = ''
      remove-references-to -t ${pkgs.nfs-utils} $out/bin/mount.nfs
      for name in mount.nfs4 umount.nfs umount.nfs4; do
        ln -s mount.nfs $out/bin/$name
      done
    '';
  };
in
{
  options.chalkos.k8s.longhorn.enable = lib.mkOption {
    type = lib.types.bool;
    default = false;
    description = "Whether the image carries what Longhorn runs on the host: iscsid and iscsiadm, the NFS client, the `iscsi_tcp` and `dm_crypt` kernel modules, loaded at boot, and links for `iscsiadm`, `fstrim`, `cryptsetup`, `dmsetup` and `mount` in `/usr/bin` and `/usr/sbin`.";
  };

  config = lib.mkIf config.chalkos.k8s.longhorn.enable {
    # Longhorn's node check expects dm_crypt to be loaded. iscsi_tcp would otherwise load on the
    # first login.
    boot.kernelModules = [
      "iscsi_tcp"
      "dm_crypt"
    ];

    # mount finds mount.nfs on the system path.
    environment.systemPackages = [ nfs ];

    chalkos.k8s.hostTools = {
      iscsiadm = "${iscsi}/bin/iscsiadm";
      fstrim = "${pkgs.util-linux}/bin/fstrim";
      cryptsetup = "${lib.getBin pkgs.cryptsetup}/bin/cryptsetup";
      dmsetup = "${lib.getBin pkgs.lvm2}/bin/dmsetup";
      # The CSI plugin mounts RWX volumes in the host's mount namespace, so that the mounts outlive
      # the plugin.
      mount = "${pkgs.util-linux}/bin/mount";
    };

    environment.etc = {
      "iscsi/iscsid.conf".source = "${iscsi}/etc/iscsi/iscsid.conf";
      "iscsi/initiatorname.iscsi".source = initiatorName;
    }
    // lib.listToAttrs (map (d: lib.nameValuePair "iscsi/${d}" { source = "${db}/${d}"; }) dbDirs);

    systemd.tmpfiles.settings.k8s-iscsi = {
      ${db}.d.mode = "0700";
      # Written only once. %m is the machine ID of the boot that writes it.
      ${initiatorName}.f = {
        mode = "0600";
        argument = "InitiatorName=iqn.2026-11.dev.chalkos:%m";
      };
    }
    // lib.genAttrs (map (d: "${db}/${d}") dbDirs) (_: {
      d.mode = "0700";
    });

    # Longhorn finds iscsid by its process name, so the service runs from boot. The socket starts it
    # again if it stops.
    systemd.sockets.iscsid = {
      description = "Open-iSCSI iscsid socket";
      wantedBy = [ "sockets.target" ];
      listenStreams = [ "@ISCSIADM_ABSTRACT_NAMESPACE" ];
    };
    systemd.services.iscsid = {
      description = "Open-iSCSI";
      wantedBy = [ "multi-user.target" ];
      after = [
        "network.target"
        "systemd-tmpfiles-setup.service"
      ];
      before = [ "remote-fs-pre.target" ];
      unitConfig.RequiresMountsFor = [ db ];
      # Longhorn runs iscsiadm in iscsid's mount namespace, which must be the host's. The sandbox
      # can therefore only use settings that need no mount namespace. The capabilities are for
      # locking memory, raising the priority, avoiding the OOM killer, loading transport modules and
      # handling iSCSI's netlink and connections.
      serviceConfig = {
        Type = "notify";
        NotifyAccess = "main";
        ExecStart = "${iscsi}/bin/iscsid -f";
        KillMode = "mixed";
        Restart = "on-failure";
        CapabilityBoundingSet = [
          "CAP_SYS_ADMIN"
          "CAP_NET_ADMIN"
          "CAP_NET_RAW"
          "CAP_IPC_LOCK"
          "CAP_SYS_NICE"
          "CAP_SYS_RESOURCE"
          "CAP_SYS_MODULE"
          "CAP_DAC_OVERRIDE"
        ];
        NoNewPrivileges = true;
        RestrictAddressFamilies = [
          "AF_UNIX"
          "AF_NETLINK"
          "AF_INET"
          "AF_INET6"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        SystemCallArchitectures = "native";
        UMask = "0077";
      };
    };
  };
}
