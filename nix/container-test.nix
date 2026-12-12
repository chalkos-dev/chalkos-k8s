# The container test, which brings a cluster of the container platform's image up in Docker: the
# test program, test/container, with what it reads from its environment. Docker is out of the Nix
# sandbox's reach, so the test runs as an app, nix run .#container-test, rather than as a check;
# its arguments go to the test program.
{
  pkgs,
  lib,
  chalkos-k8s,
  chalkctl,
  image,
  kubernetesImages,
}:
let
  program = chalkos-k8s.overrideAttrs (old: {
    pname = "chalkos-k8s-container-test";
    buildPhase = ''
      runHook preBuild
      go test -c -o chalkos-k8s-container-test ./test/container
      runHook postBuild
    '';
    installPhase = ''
      runHook preInstall
      install -Dm755 chalkos-k8s-container-test $out/bin/chalkos-k8s-container-test
      runHook postInstall
    '';
    meta = old.meta // {
      mainProgram = "chalkos-k8s-container-test";
    };
  });
  registry = import ./testing/registry-image.nix { inherit pkgs; };
in
pkgs.writeShellApplication {
  name = "chalkos-k8s-container-test";
  text = ''
    export CHALKOS_K8S_CONTAINER_IMAGE=${image}
    export CHALKOS_K8S_REGISTRY_IMAGE=${registry}
    export CHALKLAB_K8S_IMAGES=${kubernetesImages}/images.json
    export CHALKLAB_CHALKCTL=${lib.getExe chalkctl}
    export CHALKLAB_SECRETS=${../test/fixtures/secrets/lab.json}
    export CHALKLAB_FIXTURES=${../test/fixtures}
    exec ${lib.getExe program} -test.v -test.timeout 45m "$@"
  '';
}
