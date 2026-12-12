# The Kubernetes flavor: an image that imports this module carries the flavor k8s and accepts the
# kinds of k8s.chalkos.dev. chalkos.k8s.version selects the Kubernetes release whose kubelet the
# image is for, and chalkos.k8s.cni.provider the CNI; the image's flavor facts name both. The parts
# that run the node in a cluster come with the ports that follow; kinds.nix declares the kinds,
# releases.nix pins the releases and kubelet.nix builds a release's kubelet.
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
  # The option types the k8s kinds share: their API group and version, which the chalkos project
  # keeps for chalkos-k8s.
  k8sTypes.group = {
    group = "k8s.chalkos.dev";
    version = "v1alpha1";
  };
  refusalTests = import ./refusal-tests.nix { inherit lib pkgs; };
  # chalkos-k8s's programs, built from the image's own nixpkgs, so an image of another architecture
  # gets binaries of its own.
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
    cni.provider = lib.mkOption {
      type = lib.types.enum [
        "flannel"
        "none"
      ];
      default = "flannel";
      description = "CNI of the cluster: `flannel`, whose settings the kind Flannel holds, or `none` for a CNI the cluster's add-ons install.";
    };
  };

  config = {
    _module.args = { inherit k8sTypes chalkos-k8s; };

    chalkos.flavor = "k8s";
    chalkos.forwarding.enable = true;
    # What the image fixes about Kubernetes, which orchestration expressions read as node.image.
    chalkos.flavorFacts = {
      kubernetes = cfg.package.version;
      cni = cfg.cni.provider;
    };
    # The Kubernetes release on the image's OCI manifest, for registries and their users to read.
    chalkos.imageDirectory.annotations."dev.chalkos.k8s.version" = cfg.package.version;

    # The examples' configs are accepted on the node r1; the refusal cases of tests/refusals.json
    # are refused.
    chalkos.tests =
      lib.mapAttrs (
        name: t:
        let
          dir = ./tests + "/${lib.removePrefix "k8s-" name}";
        in
        t
        // {
          node = "r1";
          # The outputs' golden files, tests/<example>/<output>.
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
