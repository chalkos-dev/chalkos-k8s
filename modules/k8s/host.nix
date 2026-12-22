# Host paths that workloads on every Kubernetes image can rely on:
#
# - /lib/modules, which DaemonSets mount by hostPath. It links to the image's module tree. That tree
#   contains its own files, so a pod can read the modules without mounting the store.
# - Links below /usr for programs that operators run in the host's mount namespace through nsenter.
#   They go through the base's option chalkos.usr.links. Features and an image's
#   chalkos.k8s.hostTools add the programs.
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

    # The root is a tmpfs, so create the link at each boot. This does not apply to containers: their
    # root is the image's, read-only, and the modules belong to the host's kernel.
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
