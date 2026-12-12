# The registry the container test's nodes pull from: crane's in-memory registry as an OCI image
# for docker load, which the test runs on the nodes' Docker network and pushes the images of
# kubernetes-images.nix to.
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
