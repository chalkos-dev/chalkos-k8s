# The documentation site, built from zensical.toml and docs/ with the theme of the chalkos sites,
# which comes from the pinned chalkos. The build is strict: it fails on a broken link, on a page
# missing from the navigation and on a navigation entry without a page. Only files tracked by git
# are part of the flake's source.
{ pkgs, chalkos }:
let
  inherit (pkgs) lib;
  # The files outside docs/ that the pages include as snippets, by directory.
  snippets = {
    "examples/bgp-extension" = [
      "flake.nix"
      "extensions/bgp.nix"
      "extensions/bgp-peers.jq"
      "extensions/bird-conf-check.jq"
      "extensions/bird.conf.tmpl"
      "extensions/bird-credentials.rs"
      "extensions/default.nix"
      "extensions/tests/fabric/bird-conf/bird.conf"
    ];
    "examples/homelab" = [
      "bgp/fabric.yaml"
      "cluster/cluster.yaml"
      "nodes/node1.yaml"
    ];
    "modules/k8s" = [
      "bgp.nix"
      "cluster.nix"
      "default.nix"
      "firewall.nix"
      "hooks.nix"
      "node.nix"
      "operations.nix"
      "orchestration.nix"
      "rotations.nix"
      "secrets.nix"
    ];
    "pkg/agent" = [ "join.go" ];
    "pkg/hooks" = [ "etcd.go" ];
    "pkg/kubernetes/node" = [ "node_test.go" ];
    "pkg/kubernetes/pki" = [
      "controlplane.go"
      "secrets.go"
    ];
    "pkg/kubernetes/clusterregistry" = [ "registry.go" ];
    "pkg/registry" = [ "registry.go" ];
    "modules/k8s/sim" = [
      "bring-up.golden"
      "quorum-gate.golden"
      "rotate-cas.golden"
      "rotate-cas-restart-fails.golden"
    ];
  };
in
chalkos.lib.docs.mkSite {
  inherit pkgs;
  name = "chalkos-k8s-docs";
  src = lib.fileset.toSource {
    root = ../../.;
    fileset = lib.fileset.unions (
      [
        ../../zensical.toml
        ../../docs
      ]
      ++ lib.concatLists (lib.mapAttrsToList (dir: map (path: ../../. + "/${dir}/${path}")) snippets)
    );
  };
}
