# The comments # --8<-- mark the section the docs include.

# The Kubernetes flavor. An image that imports this module has the flavor k8s and accepts the kinds
# of k8s.chalkos.dev, which kinds.nix declares. chalkos.k8s.version selects the Kubernetes release
# of the kubelet: releases.nix pins the releases and kubelet.nix builds them.
# chalkos.k8s.cni.provider selects the CNI. The image's flavor facts record both.
{
  chalkosLib,
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.chalkos.k8s;
  releases = import ./releases.nix;
  newest = lib.last (lib.sort lib.versionOlder (lib.attrNames releases));
  # Shared by all k8s kinds: their API group and version. The chalkos project reserves the group for
  # chalkos-k8s.
  k8sTypes.group = {
    group = "k8s.chalkos.dev";
    version = "v1alpha1";
  };
  # The sandbox that k8s-prepare, k8s-controlplane, k8s-agent and k8s-vip start from. They run as
  # root, and each adds only the capabilities, socket families and paths it needs.
  #
  # ProtectSystem=strict alone would make /run read-only. But ProtectControlGroups and
  # ProtectKernelTunables, which hardened also sets, make systemd treat /run as a mount of its own,
  # and it then stays writable. ReadOnlyPaths closes it. A unit's RuntimeDirectory, StateDirectory
  # and ReadWritePaths stay writable.
  rootSandbox = chalkosLib.sandbox.hardened // {
    ReadOnlyPaths = [ "/run" ];
  };
  refusalTests = import ./refusal-tests.nix { inherit lib pkgs; };
  # Built with the image's own nixpkgs, so that an image gets binaries for its architecture.
  chalkos-k8s = pkgs.callPackage ../../nix/packages/chalkos-k8s.nix { };
in
{
  imports = [
    ./kinds.nix
    ./cluster.nix
    ./features.nix
    ./node.nix
    ./agent.nix
    ./hooks.nix
    ./containerd.nix
    ./cni.nix
    ./firewall.nix
    ./registries.nix
    ./secrets.nix
    ./operations.nix
    ./rotations.nix
    ./orchestration.nix
    ./container.nix
  ];

  options.chalkos.k8s = {
    version = lib.mkOption {
      type = lib.types.enum (lib.attrNames releases);
      default = newest;
      example = "1.36";
      description = "Minor release of Kubernetes the image is for, one of releases.nix, the newest by default; it selects `chalkos.k8s.package`.";
    };
    package = lib.mkOption {
      type = lib.types.package;
      default = pkgs.callPackage ./kubelet.nix { inherit (releases.${cfg.version}) version hash; };
      defaultText = lib.literalMD "the kubelet of the release `chalkos.k8s.version` selects";
      description = "The kubelet of the image's Kubernetes release, built from its source, whose version the image's flavor facts name.";
    };
    kubeProxy.enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "Whether the control planes apply kube-proxy. Turn it off for a cluster whose CNI routes Services itself, such as Cilium with its kube-proxy replacement; flannel does not. Every image of the cluster, the workers' too, needs the same setting: an image with kube-proxy requires `images.proxy` in the `Cluster` document, and one without it refuses the field. The control planes do not delete a kube-proxy that already runs.";
    };
    cni.provider = lib.mkOption {
      type = lib.types.enum [
        "flannel"
        "none"
      ];
      default = "flannel";
      description = "CNI of the cluster: `flannel`, whose settings the kind Flannel holds, or `none` for a CNI the cluster's add-ons install.";
    };
    cni.daemonSets = lib.mkOption {
      type = lib.types.listOf (lib.types.strMatching "[a-z0-9-]+/[a-z0-9.-]+");
      default = [ ];
      example = [ "kube-system/cilium" ];
      description = "DaemonSets of the cluster's own CNI, as `namespace/name`. After a reboot, a run goes on to the next node only once their pods on the rebooted node are Ready. Each DaemonSet must run a pod on every node with this image. Otherwise the run stops at a node without one and leaves it cordoned.";
    };
  };

  config = {
    _module.args = { inherit k8sTypes chalkos-k8s rootSandbox; };

    # --8<-- [start:flavor]
    chalkos.flavor = "k8s";
    chalkos.forwarding.enable = true;
    # The Kubernetes properties that are fixed in the image. Orchestration expressions read them as
    # node.image.
    chalkos.flavorFacts = {
      kubernetes = cfg.package.version;
      cni = cfg.cni.provider;
    };
    # --8<-- [end:flavor]
    # Records the Kubernetes release on the image's OCI manifest, for registries and their users.
    chalkos.imageDirectory.annotations."dev.chalkos.k8s.version" = cfg.package.version;

    # The node r1 must accept the examples' configs and refuse the cases of tests/refusals.json.
    chalkos.tests =
      lib.mapAttrs (
        name: t:
        let
          dir = ./tests + "/${lib.removePrefix "k8s-" name}";
        in
        t
        // {
          node = "r1";
          # The golden files of the outputs are in tests/<example>/<output>.
          outputs = lib.genAttrs [ "k8s-cluster" ] (
            output:
            let
              golden = dir + "/${output}";
            in
            if builtins.pathExists golden then golden else pkgs.emptyDirectory
          );
        }
      ) (chalkosLib.exampleTests "k8s" ../../examples)
      // refusalTests "k8s" ./tests/refusals.json;
  };
}
