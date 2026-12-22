# The registry of the container test: crane's in-memory registry as an image for docker load. The
# test runs it on the nodes' Docker network and pushes the images of kubernetes-images.nix to it.
{ pkgs }:
pkgs.dockerTools.streamLayeredImage {
  name = "chalkos-k8s/test-registry";
  tag = "latest";
  config.Entrypoint = [
    (pkgs.lib.getExe' pkgs.crane "crane")
    "registry"
    "serve"
    "--address"
    ":5000"
  ];
}
