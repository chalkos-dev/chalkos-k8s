# Tests of the cluster registry:
#
# - the refusals of bad fields, of a reader CA that is not a PEM certificate, and of a control plane
#   that serves no endpoint,
# - the files of the output k8s-registry on a node that serves an endpoint, with and without reader
#   CAs, and their absence on a node that serves none,
# - the effects of a new port, new reader CAs, a moved address and a Volume at the storage.
#
# Each config adds the documents of its case to the cluster of tests/registry/cluster.yaml.
{ pkgs }:
let
  inherit (pkgs) lib;
  # The config of the case file together with the cluster's documents.
  config =
    file:
    builtins.toFile "k8s-registry-${baseNameOf file}" (
      builtins.readFile ./tests/registry/cluster.yaml + "---\n" + builtins.readFile file
    );
  # The config of file with another IPv6 address for the node.
  moved =
    file:
    builtins.toFile "moved-${baseNameOf file}" (
      builtins.replaceStrings [ "fd00::13/64" ] [ "fd00::14/64" ] (builtins.readFile (config file))
    );
  # The config of file plus a Volume mounted at mountPoint.
  withVolume =
    name: file: mountPoint:
    builtins.toFile "${name}-${baseNameOf file}" (
      builtins.readFile (config file)
      + ''
        ---
        apiVersion: storage.chalkos.dev/v1alpha1
        kind: Volume
        metadata: {name: ${name}}
        spec: {size: 10G, mountPoint: ${mountPoint}}
      ''
    );
  # The schema's pattern for a mirrored host.
  host = "^(?:[A-Za-z0-9]+(([._]|__|-+)[A-Za-z0-9]+)*)$";
  tests = {
    # A Volume mounted at the registry's storage restarts the registry, so that it stores its images
    # there. A Volume mounted elsewhere does not.
    volume = {
      before = config ./tests/registry/spelled.yaml;
      config = withVolume "registry" ./tests/registry/spelled.yaml "/var/lib/k8s-registry";
      effects = [ "k8s-registry" ];
    };
    volume-elsewhere = {
      before = config ./tests/registry/spelled.yaml;
      config = withVolume "scratch" ./tests/registry/spelled.yaml "/var/lib/scratch";
      effects = [ ];
    };
    # A moved address rewrites containerd's hosts.toml only with a ClusterRegistry, whose endpoints
    # are ordered by the node's addresses. The node's network and cluster output change in both
    # cases.
    moved = {
      before = config ./tests/registry/worker.yaml;
      config = moved ./tests/registry/worker.yaml;
      effects = [
        "k8s-agent"
        "k8s-node"
        "networkd"
        "registry-mirrors"
      ];
    };
    moved-unregistered = {
      before = config ./tests/registry/unregistered.yaml;
      config = moved ./tests/registry/unregistered.yaml;
      effects = [
        "k8s-agent"
        "k8s-node"
        "networkd"
      ];
    };
    # A worker whose addresses are not endpoints is accepted and runs no registry.
    worker = {
      config = config ./tests/registry/worker.yaml;
      outputs.k8s-registry = pkgs.emptyDirectory;
    };
    # The endpoint may be written differently from the node's address. The control plane still
    # serves it, and the output has the registry's port and firewall table.
    spelled = {
      config = config ./tests/registry/spelled.yaml;
      outputs.k8s-registry = ./tests/registry/spelled/k8s-registry;
    };
    # Reader CAs are rendered into reader-cas.pem. The registry restarts because it reads them only
    # at the start. The registry mirrors restart on any change of the ClusterRegistry and write the
    # same hosts.toml.
    reader-cas = {
      before = config ./tests/registry/spelled.yaml;
      config = config ./tests/registry/reader-cas.yaml;
      outputs.k8s-registry = ./tests/registry/reader-cas/k8s-registry;
      effects = [
        "k8s-registry"
        "registry-mirrors"
      ];
    };
    # A new port restarts the registry and rewrites containerd's hosts.toml.
    port = {
      before = config ./tests/registry/spelled.yaml;
      config = config ./tests/registry/port.yaml;
      effects = [
        "k8s-registry"
        "registry-mirrors"
      ];
    };
    # Hosts with two separators in a row and a port below 1024 are refused.
    bad-fields = {
      config = config ./tests/registry/bad-fields.yaml;
      refusals = [
        {
          message =
            "ClusterRegistry \"cluster\": - at '/spec/mirrors/1': 'a..b' does not match pattern '${host}'\n"
            + "- at '/spec/mirrors/2': 'foo-.bar' does not match pattern '${host}'\n"
            + "- at '/spec/port': minimum: got 443, want 1,024";
        }
      ];
    };
    # A reader CA that is not a PEM certificate is refused.
    bad-reader-cas = {
      config = config ./tests/registry/bad-reader-cas.yaml;
      refusals = [
        {
          kind = "ClusterRegistry";
          name = "cluster";
          path = "spec";
          message = "readerCAs[0]: the bundle holds data that is not PEM";
        }
      ];
    };
    # A control plane whose addresses are not endpoints is refused. node.addresses comes from the
    # test's Network.
    elsewhere = {
      config = config ./tests/registry/elsewhere.yaml;
      refusals = [
        {
          kind = "ClusterRegistry";
          name = "cluster";
          path = "spec.endpoints";
          message = "the control plane r1 serves the cluster registry, but the ClusterRegistry's endpoints name none of its static addresses (192.0.2.13, fd00::13); add one of them to the endpoints and apply the config to every node";
        }
      ];
    };
  };
in
lib.mapAttrs' (name: t: lib.nameValuePair "k8s-registry-${name}" (t // { node = "r1"; })) tests
