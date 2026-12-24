# The program chalkos-k8s, which renders the outputs and runs the commands of the flavor's units. It
# is built with the Go release of the pinned chalkos. The check go-test runs its Go tests from the
# same source.
{
  lib,
  buildGoModule,
  chalkos,
}:
(buildGoModule.override { inherit (chalkos) go; }) {
  pname = "chalkos-k8s";
  version = import ../../version.nix;
  src = lib.fileset.toSource {
    root = ../..;
    fileset = lib.fileset.unions [
      ../../go.mod
      ../../go.sum
      ../../cmd
      ../../pkg
      # Fixtures of the Go tests, and the programs of the VM checks.
      ../../test/fixtures
      ../../test/nodecheck
      ../../test/registrycheck
      # Built as test programs by nix/e2e.nix and nix/container-test.nix.
      ../../test/e2e
      ../../test/container
    ];
  };
  vendorHash = "sha256-+SgfhL2S1ob9jGYongOlLDgB+jeFC2LlycSLoyxQgRk=";
  subPackages = [ "cmd/chalkos-k8s" ];
  doCheck = false;
  env.CGO_ENABLED = 0;
  ldflags = [ "-s" ];
  meta.mainProgram = "chalkos-k8s";
}
