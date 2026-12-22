# Support for NVIDIA's GPU operator with the driver and the toolkit on the host. The image contains:
#
# - the driver's kernel modules, built against the image's kernel and loaded at boot, and its GSP
#   firmware,
# - the config of NVIDIA's container runtime, which containerd's handler nvidia runs,
# - a unit that writes the CDI specification of the node's GPUs at boot,
# - a driver root at /usr/local/nvidia, the operator's hostPaths.driverInstallDir.
#
# The driver root has nvidia-smi and the driver's compute, utility and video libraries. The
# operator's containers mount it but not the store, so the files must work without the store: they
# have no run paths, and nvidia-smi uses the standard interpreter path. The glibc comes from the
# containers. Graphics and display libraries, which link X11 and Wayland, are left out. On the host,
# nvidia-ctk finds libnvidia-ml in the driver root itself.
#
# The driver is unfree, so the image's nixpkgs must allow it.
{
  chalkosLib,
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.chalkos.k8s.nvidia;
  inherit (pkgs.stdenv.hostPlatform) isx86_64;
  modules = if cfg.kernelModuleType == "open" then cfg.package.open else cfg.package.mod;

  # The same test nixpkgs uses for unfree packages, so that both refuse the same ones.
  allowed =
    p:
    pkgs.config.allowUnfree or false
    || builtins.getEnv "NIXPKGS_ALLOW_UNFREE" == "1"
    || (pkgs.config.allowUnfreePredicate or (_: false)) p;
  refused = lib.filter (p: p.meta.unfree or false && !allowed p) [
    cfg.package
    modules
  ];
  message = "chalkos.k8s.nvidia needs NVIDIA's unfree packages ${
    lib.concatMapStringsSep " and " lib.getName refused
  }; allow them in the image's modules, for example nixpkgs.config.allowUnfreePredicate = p: lib.elem (lib.getName p) [ ${
    lib.concatMapStringsSep " " (p: ''"${lib.getName p}"'') refused
  } ];";
  # Fails the evaluation with our message before nixpkgs refuses the package. The advice in
  # nixpkgs's own message does not work for an image's modules.
  guard = chalkosLib.internal.refuse (lib.optional (refused != [ ]) message);
  driver = guard cfg.package;

  toolkit = pkgs.nvidia-container-toolkit;
  tools = lib.getOutput "tools" toolkit;
  ctk = "${toolkit}/bin/nvidia-ctk";
  driverRootPath = "/usr/local/nvidia";
  # The libraries for the driver capabilities utility, compute and video, without the prefix lib and
  # the suffix .so. The build fails if the driver does not have one of them.
  libraries = [
    "nvidia-ml"
    "nvidia-cfg"
    "nvidia-sandboxutils"
    "cuda"
    "cudadebugger"
    "nvidia-opencl"
    "nvidia-ptxjitcompiler"
    "nvidia-nvvm"
    "nvidia-nvvm70"
    "nvidia-gpucomp"
    "nvidia-tileiras"
    "nvidia-allocator"
    "nvidia-pkcs11-openssl3"
    "nvcuvid"
    "nvidia-encode"
    "nvidia-opticalflow"
  ];
  fhsInterpreter = if isx86_64 then "/lib64/ld-linux-x86-64.so.2" else "/lib/ld-linux-aarch64.so.1";
  # The operator looks for libnvidia-ml.so.1 in lib64. lib is a link to it.
  driverRoot =
    pkgs.runCommand "nvidia-driver-root-${driver.version}"
      {
        nativeBuildInputs = [
          pkgs.patchelf
          pkgs.nukeReferences
        ];
        allowedReferences = [ ];
      }
      ''
        mkdir -p $out/bin $out/lib64
        for name in ${toString libraries}; do
          set -- ${driver}/lib/lib$name.so*
          [ -e "$1" ] || { echo "error: NVIDIA's driver ${driver.version} has no lib$name" >&2; exit 1; }
          cp -P "$@" $out/lib64/
        done
        cp ${lib.getBin driver}/bin/nvidia-smi $out/bin/
        chmod -R u+w $out
        for f in $out/bin/* $out/lib64/*; do
          [ -L "$f" ] || patchelf --remove-rpath "$f"
        done
        patchelf --set-interpreter ${fhsInterpreter} $out/bin/nvidia-smi
        # The old run paths remain in the files as strings and would reference the driver and its
        # libraries.
        nuke-refs $out/bin/* $out/lib64/*
        ln -s lib64 $out/lib
      '';
in
{
  options.chalkos.k8s.nvidia = {
    enable = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Whether the image carries NVIDIA's GPU driver, loaded at boot, with its firmware, containerd's runtime handler `nvidia`, a CDI specification of the node's GPUs written at boot and the driver's programs and libraries in `/usr/local/nvidia`, for NVIDIA's GPU operator with the driver and the toolkit on the host. The driver is unfree: the image's nixpkgs must allow it.";
    };
    runtime = lib.mkOption {
      type = lib.types.path;
      readOnly = true;
      default = "${tools}/bin/nvidia-container-runtime";
      defaultText = lib.literalMD "nvidia-container-runtime of `pkgs.nvidia-container-toolkit`";
      description = "NVIDIA's container runtime, which containerd's runtime handler `nvidia` runs as its BinaryName. Only with `chalkos.k8s.nvidia.enable`.";
    };
    kernelModuleType = lib.mkOption {
      type = lib.types.enum [
        "open"
        "proprietary"
      ];
      default = "open";
      description = ''
        Which of NVIDIA's kernel modules the image carries: `open`, NVIDIA's open modules, which
        GPUs from Turing on run, or `proprietary`, which GPUs before Turing need. Only with
        `chalkos.k8s.nvidia.enable`.
      '';
    };
    package = lib.mkOption {
      type = lib.types.package;
      default = config.boot.kernelPackages.nvidiaPackages.stable;
      defaultText = lib.literalExpression "config.boot.kernelPackages.nvidiaPackages.stable";
      description = ''
        NVIDIA's driver, of the image's kernel packages, whose kernel modules, firmware,
        programs and libraries the image carries. Only with `chalkos.k8s.nvidia.enable`.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = refused == [ ];
        inherit message;
      }
    ];

    boot.extraModulePackages = [ (guard modules) ];
    boot.kernelModules = [
      "nvidia"
      "nvidia_uvm"
      "nvidia_modeset"
      "nvidia_drm"
    ];
    # The gpu group also contains nouveau, which would claim the GPU first.
    boot.blacklistedKernelModules = [ "nouveau" ];
    chalkos.kernel.moduleGroups = [ "gpu" ];
    # GSP firmware for GPUs from Turing on: one file for Turing and one for later GPUs.
    hardware.firmware = [ driver.firmware ];

    chalkos.usr.links."local/nvidia" = driverRoot;

    # In this mode the runtime only adds the devices of the CDI specifications.
    environment.etc."nvidia-container-runtime/config.toml".source =
      (pkgs.formats.toml { }).generate "nvidia-container-runtime.toml"
        {
          nvidia-container-runtime = {
            mode = "cdi";
            runtimes = [ "${pkgs.runc}/bin/runc" ];
            modes.cdi = {
              default-kind = "nvidia.com/gpu";
              annotation-prefixes = [ "cdi.k8s.io/" ];
              spec-dirs = [
                "/etc/cdi"
                "/var/run/cdi"
              ];
            };
          };
          nvidia-container-runtime-hook.path = "${tools}/bin/nvidia-container-runtime-hook";
          nvidia-ctk.path = ctk;
        };

    # Pods select this handler with the runtime class nvidia.
    chalkos.k8s.containerd.runtimes.nvidia.options = {
      BinaryName = cfg.runtime;
      SystemdCgroup = true;
    };

    # Units write CDI specifications here at boot, and so does the operator's device plugin.
    systemd.tmpfiles.settings.k8s-cdi."/run/cdi".d.mode = "0755";

    # ExecStartPre creates the control devices. NVML, which runs as root, creates /dev/nvidia<N> for
    # each GPU.
    systemd.services.k8s-nvidia-cdi = {
      description = "Write the CDI specification of the node's NVIDIA GPUs";
      wantedBy = [ "multi-user.target" ];
      after = [
        "systemd-modules-load.service"
        "systemd-tmpfiles-setup.service"
      ];
      before = [
        "containerd.service"
        "kubelet.service"
      ];
      # Do not set LD_LIBRARY_PATH: nixpkgs's nvidia-ctk tries dlopen before the driver root and
      # aborts when dlopen finds the library.
      serviceConfig = chalkosLib.sandbox.noExec // {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStartPre = "${ctk} system create-device-nodes --control-devices";
        ExecStart = lib.concatStringsSep " " [
          "${ctk} cdi generate"
          "--output=/var/run/cdi/nvidia.yaml"
          "--driver-root=${driverRootPath}"
          "--ldconfig-path=${lib.getBin pkgs.glibc}/bin/ldconfig"
          "--nvidia-cdi-hook-path=${tools}/bin/nvidia-cdi-hook"
        ];
      };
    };
  };
}
