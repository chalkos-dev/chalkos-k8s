# containerd on k8s images: its binaries, the CNI plugins and the CRI settings.
{
  chalkos-k8s,
  chalkosLib,
  config,
  lib,
  pkgs,
  ...
}:
let
  flannel = config.chalkos.k8s.cni.provider == "flannel";
  # containerd's config imports the settings that depend on the node's config from here.
  importDir = "/run/containerd/conf.d";
  clusterSettings = "${importDir}/k8s.toml";
  # CNI DaemonSets such as Cilium's or Calico's copy their plugins here by hostPath. containerd
  # searches it before the store's plugins, so a DaemonSet's plugin wins over one of the same name.
  daemonSetPlugins = "/opt/cni/bin";
  # The pod network's configuration. DaemonSets write it to /etc/cni/net.d by default, but /etc is
  # read-only, so that path links to this directory on VAR.
  confDir = "/var/lib/cni/net.d";

  # The iptables the CNI plugins use from containerd's path. The copy leaves out iptables-apply and
  # ip6tables-apply, which are bash scripts. The other tools link to xtables-nft-multi within the
  # copy, so it does not reference the original package.
  iptables = pkgs.chalkos.trimPackage {
    from = pkgs.iptables;
    drop = [
      "bin/iptables-apply"
      "bin/ip6tables-apply"
    ];
  };

  # The pod sandbox image of the Cluster documents in c, which is config or oldConfig.
  sandboxImage =
    c: "${chalkosLib.cel.specs c "k8s.chalkos.dev/v1alpha1" "Cluster"}.map(s, s.images.pause)";
  # The plugins of chalkos.k8s.cni.plugins and, with flannel, its own plugin. They are copied so
  # that the store contains only these.
  cniPlugins = pkgs.chalkos.trimPackage {
    from = pkgs.cni-plugins;
    pname = "cni-plugins-chalkos";
    keep =
      lib.sort lib.lessThan (lib.unique config.chalkos.k8s.cni.plugins)
      ++ lib.optional flannel "${pkgs.cni-plugin-flannel}/bin/flannel";
  };
in
{
  options.chalkos.k8s.containerd.allowMacAdmin = lib.mkOption {
    type = lib.types.bool;
    default = false;
    description = ''
      Whether privileged containers may hold `CAP_MAC_ADMIN`, as the Security Profiles Operator
      needs. With it, such a container can switch the module policy to permissive, which
      `chalkctl status` then reports as tampered. No container ever holds `CAP_SYS_MODULE`: the
      kernel loads the modules pods need, on demand or at boot.
    '';
  };

  options.chalkos.k8s.containerd.runtimes = lib.mkOption {
    type = lib.types.attrsOf (
      lib.types.submodule {
        options = {
          runtimeType = lib.mkOption {
            type = lib.types.str;
            default = "io.containerd.runc.v2";
            description = "containerd's runtime type of the handler.";
          };
          options = lib.mkOption {
            inherit (pkgs.formats.toml { }) type;
            default = { };
            example = {
              BinaryName = "/nix/store/…/bin/nvidia-container-runtime";
            };
            description = "The handler's options, as containerd's CRI plugin takes them.";
          };
        };
      }
    );
    default = { };
    example = lib.literalExpression ''{ kata.options.ConfigPath = "/etc/kata/configuration.toml"; }'';
    description = ''
      containerd's runtime handlers besides `runc`, by name, which a RuntimeClass's `handler`
      names. They are part of containerd's read-only config, built with the image.
    '';
  };

  config = {
    assertions = [
      {
        assertion = !(config.chalkos.k8s.containerd.runtimes ? runc);
        message = "chalkos.k8s.containerd.runtimes names runc, which is containerd's own handler; give yours another name";
      }
    ];

    # Copy only containerd and its runc shim into the store. ctr and containerd-stress make up half
    # of the package.
    nixpkgs.overlays = [
      (final: prev: {
        containerd = final.chalkos.trimPackage {
          from = prev.containerd;
          keep = [
            "containerd"
            "containerd-shim-runc-v2"
          ];
        };
      })
    ];

    system.build.chalkosCNIPlugins = cniPlugins;

    # NixOS's path with our copy of iptables. containerd runs the CNI plugins, and portmap programs
    # nftables with nft.
    systemd.services.containerd.path = lib.mkForce [
      pkgs.containerd
      pkgs.runc
      iptables
      pkgs.nftables
    ];
    # containerd's shims, runc and every container inherit this bounding set. It leaves out loading
    # modules and administering LSMs, including IPE's module policy. Keep it a single assignment: a
    # second CapabilityBoundingSet= line would add its capabilities back.
    systemd.services.containerd.serviceConfig.CapabilityBoundingSet =
      "~CAP_SYS_MODULE"
      + lib.optionalString (!config.chalkos.k8s.containerd.allowMacAdmin) " CAP_MAC_ADMIN";

    environment.systemPackages = lib.mkIf config.chalkos.debug.tools [ pkgs.cri-tools ];

    virtualisation.containerd = {
      enable = true;
      settings = lib.mkForce {
        version = 4;
        # The settings from the Cluster document, written by k8s-containerd-config. Until that file
        # exists the pattern matches nothing, and containerd starts with its own settings.
        imports = [ "${importDir}/*.toml" ];
        plugins."io.containerd.cri.v1.images" = {
          # The hosts.toml files made from the Mirror and Registry documents. containerd reads them
          # on every pull.
          registry.config_path = "/run/containerd/certs.d";
        };
        plugins."io.containerd.cri.v1.runtime" = {
          cni = {
            bin_dirs = [
              daemonSetPlugins
              "${cniPlugins}/bin"
            ];
            conf_dir = confDir;
          };
          containerd.runtimes = {
            runc.options.SystemdCgroup = true;
          }
          // lib.mapAttrs (_: r: {
            runtime_type = r.runtimeType;
            inherit (r) options;
          }) config.chalkos.k8s.containerd.runtimes;
          # containerd 2.4 always reads CDI specifications: those of the image in /etc/cdi, and
          # those that units write at boot, such as NVIDIA's, in /var/run/cdi.
          cdi_spec_dirs = [
            "/etc/cdi"
            "/var/run/cdi"
          ];
        };
      };
    };

    # Writes the pod sandbox image from the Cluster document. containerd does not depend on this
    # unit, because without the file it starts with its own sandbox image.
    systemd.services.k8s-containerd-config = {
      description = "Write containerd's settings from the Cluster document";
      chalkos.kinds = [ "Cluster" ];
      wantedBy = [ "containerd.service" ];
      before = [ "containerd.service" ];
      after = [ "chalkos-config.service" ];
      # It only reads the Cluster document and writes below /run/containerd, so it needs no
      # capability.
      serviceConfig = chalkosLib.sandbox.hardened // {
        ReadWritePaths = [ "/run/containerd" ];
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${lib.getExe chalkos-k8s} containerd-config ${clusterSettings}";
      };
    };

    # Containers run from snapshots below containerd's root, but VAR is mounted noexec, so make the
    # root an exec path. It must be mounted before containerd starts. Set-user-ID files work,
    # because images contain them, such as ping and sudo; restrict them in a pod's securityContext.
    # Device files do not work.
    chalkos.storage.execPaths."/var/lib/containerd".suid = true;
    systemd.services.containerd.unitConfig.RequiresMountsFor = [ "/var/lib/containerd" ];

    # A separate tmpfs that allows executing the plugins DaemonSets install. It is empty after each
    # boot until the DaemonSets copy their plugins again.
    fileSystems.${daemonSetPlugins} = {
      device = "tmpfs";
      fsType = "tmpfs";
      options = [
        "mode=0755"
        "nosuid"
        "nodev"
      ];
    };

    environment.etc."cni/net.d".source = confDir;

    # systemd also creates /run/containerd when containerd starts, but k8s-containerd-config and
    # k8s-registry-mirrors write to it before that. Their sandboxes can only write to directories
    # that exist.
    systemd.tmpfiles.rules = [
      "d ${confDir} 0755 root root -"
      "d /run/containerd 0755 root root -"
    ];

    # containerd reads the pod sandbox image only when it starts. A restart does not touch running
    # containers; pods started later get the new sandbox image.
    chalkos.effects.containerd-config = {
      when = "${sandboxImage "config"} != ${sandboxImage "oldConfig"}";
      restart = [
        "k8s-containerd-config.service"
        "containerd.service"
      ];
    };
  };
}
