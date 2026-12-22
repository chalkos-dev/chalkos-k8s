# Checks that the flakes of the templates and examples still evaluate against this flake. It
# replaces their chalkos-k8s input with this flake, and the user's bootstrap-ca.pem with the test
# secrets' one. It only evaluates the images and does not build them.
{
  lib,
  pkgs,
  self,
  chalkos,
  flakes,
}:
let
  bootstrapCA = ../../test/fixtures/secrets/bootstrap-ca.pem;
  # This flake, but with a mkImages that always uses the test secrets' Bootstrap CA.
  chalkos-k8s = self // {
    inputs = self.inputs // {
      chalkos = chalkos // {
        lib = chalkos.lib // {
          mkImages = args: chalkos.lib.mkImages (args // { inherit bootstrapCA; });
        };
      };
    };
  };
  outputsOf =
    dir:
    (import (dir + "/flake.nix")).outputs {
      self = {
        outPath = dir;
      };
      inherit chalkos-k8s;
    };
  images = lib.concatMap (
    dir:
    lib.mapAttrsToList (_: system: system.config.system.build.toplevel.drvPath)
      (outputsOf dir).nixosConfigurations
  ) flakes;
in
pkgs.writeText "chalkos-k8s-templates" (lib.concatLines images)
