# The pod network of the image. flannel connects pods across nodes with VXLAN; chalkos-k8s renders
# its objects from the node's config. With none, the cluster's Addon documents have to install a
# network.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.chalkos.k8s.cni;
  # The reference plugins nixpkgs builds, such as bridge and portmap.
  referencePlugins = map baseNameOf pkgs.cni-plugins.subPackages;
  # The plugins flannel's network needs. flannel delegates to bridge with host-local addresses,
  # portmap serves host ports, and containerd sets up each pod's loopback interface with loopback.
  flannelPlugins = [
    "bridge"
    "host-local"
    "loopback"
    "portmap"
  ];
in
{
  options.chalkos.k8s.cni = {
    plugins = lib.mkOption {
      type = lib.types.listOf (lib.types.enum referencePlugins);
      example = [ "bandwidth" ];
      description = ''
        CNI reference plugins the image ships, in containerd's plugin directory. With
        `flannel` they are bridge, host-local, loopback and portmap, which its network runs,
        besides flannel's own plugin; with `none` every reference plugin nixpkgs builds, since
        the cluster's own network may use any. Definitions add to these; `lib.mkForce`
        replaces them. containerd searches `/opt/cni/bin`, where CNI DaemonSets install their
        plugins, before this directory, so a DaemonSet's plugin of the same name wins.
      '';
    };
  };

  # This is a definition and not the option's default, so that an image can add to it.
  config.chalkos.k8s.cni.plugins =
    if cfg.provider == "flannel" then flannelPlugins else referencePlugins;
}
