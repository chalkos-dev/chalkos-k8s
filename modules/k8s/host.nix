# What every Kubernetes image gives the workloads that integrate with the host: /lib/modules, as
# DaemonSets mount it by hostPath, and links below /usr for the programs operators run in the
# host's mount namespace through nsenter. /lib/modules leads to the image's module tree, whose
# files are its own, so a pod that mounts it reads the modules without the store. The links are
# chalkos.usr.links of the base, which the flavor's features and an image's chalkos.k8s.hostTools
# fill.
{
  config,
  lib,
  ...
}:
{
  options.chalkos.k8s.hostTools = lib.mkOption {
    type = lib.types.attrsOf lib.types.path;
    default = { };
    example = lib.literalExpression ''{ fstrim = "''${pkgs.util-linux}/bin/fstrim"; }'';
    description = ''
      Programs of the image, by name, that the image links into `/usr/bin` and `/usr/sbin`, where
      workloads find them when they run them in the host's mount namespace through `nsenter`, as
      Longhorn runs `fstrim`. Empty by default; features add theirs.
    '';
  };

  config = {
    assertions = map (n: {
      assertion = builtins.match "[A-Za-z0-9._+-]+" n != null;
      message = "chalkos.k8s.hostTools names ${n}, which is no file name";
    }) (lib.attrNames config.chalkos.k8s.hostTools);

    # The root is a tmpfs, so the link is made at each boot. A container's root is the image's,
    # read-only, and the modules are its host kernel's.
    systemd.tmpfiles.settings.k8s-lib-modules = lib.mkIf (config.chalkos.platform.name != "container") {
      "/lib".d.mode = "0755";
      "/lib/modules"."L+".argument = "${config.system.build.chalkosKernelModules}/lib/modules";
    };

    chalkos.usr.links = lib.concatMapAttrs (name: program: {
      "bin/${name}" = program;
      "sbin/${name}" = program;
    }) config.chalkos.k8s.hostTools;
  };
}
