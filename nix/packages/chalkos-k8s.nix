# chalkos-k8s's programs, built with the Go toolchain of the pinned chalkos, which names the Go
# release of chalkos's go.mod: `chalkos-k8s`, which renders the outputs and runs the commands of the
# flavor's units. Its Go tests run in the check go-test, which builds the same source.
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
      # The documents and schemas the Go tests read, and the VM checks' programs.
      ../../test/fixtures
      ../../test/nodecheck
      ../../test/registrycheck
      # The end-to-end tests, which nix/e2e.nix builds as a test program, and the container
      # test, which nix/container-test.nix builds.
      ../../test/e2e
      ../../test/container
    ];
  };
  vendorHash = "sha256-tHxzBYkCq8YBQL4oxB8sSU8Bpf1Y+jRpxvaRdyHKAqQ=";
  subPackages = [ "cmd/chalkos-k8s" ];
  doCheck = false;
  env.CGO_ENABLED = 0;
  ldflags = [ "-s" ];
  meta.mainProgram = "chalkos-k8s";
}
