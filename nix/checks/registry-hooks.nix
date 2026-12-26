# The check registry-hooks. The registry hooks learn from registry.env whether the node serves the
# cluster registry. A hook that does not find the file answers OK and says that the node serves
# none, so a wrong path or a sandbox that hides the file causes no error. Only checks that boot VMs
# would notice it otherwise. This one proves that:
#
# - the path in the hook program is the one on which the registry's unit depends,
# - the sandbox of each hook binds the file's directory. chalkd hides /run/chalkos from every hook.
#
# The check only evaluates the image. The VM check registry runs the hooks.
{
  pkgs,
  # The evaluated configuration of an image with the flavor.
  config,
}:
let
  inherit (pkgs) lib;
  goConstant = import ./go-constant.nix { inherit lib; };
  hookPath = goConstant ../../pkg/kubernetes/clusterregistry/registry.go "EnvFile";
  unitPath = config.systemd.services.k8s-registry.unitConfig.ConditionPathExists;
  # The paths that the hook's sandbox binds. A leading - lets the hook run without the path.
  boundPaths =
    name:
    map (lib.removePrefix "-") (
      lib.toList (config.chalkos.hooks.${name}.sandbox.BindReadOnlyPaths or [ ])
    );
  blindHooks = lib.filter (name: !lib.elem (dirOf hookPath) (boundPaths name)) [
    "registry-catalog"
    "registry-delete"
    "registry-gc"
  ];
in
assert lib.assertMsg (
  hookPath == unitPath
) "the registry hooks look for ${hookPath}, but k8s-registry.service depends on ${unitPath}";
assert lib.assertMsg (
  blindHooks == [ ]
) "the sandbox hides ${hookPath} from ${lib.concatStringsSep ", " blindHooks}";
pkgs.runCommand "chalkos-k8s-registry-hooks" { } "touch $out"
