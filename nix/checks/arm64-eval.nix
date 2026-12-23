# Evaluates the arm64 release images on x86-64, so that nix flake check fails when one of them no
# longer evaluates. It builds none of them, which would need an arm64 builder. The check arm64-images
# builds those of the newest minor.
{ pkgs, images }:
let
  inherit (pkgs) lib;
  # Everything a release would build from an image.
  derivationsOf =
    image:
    [
      image
      image.oci
      image.sbom
    ]
    ++ lib.optional (image ? containerDisk) image.containerDisk;
  # An image without a system of its own would be an x86-64 image.
  evaluate =
    name: image:
    let
      inherit (image.nixos.pkgs.stdenv.hostPlatform) system;
    in
    assert lib.assertMsg (
      system == "aarch64-linux"
    ) "the arm64 release image ${name} is built for ${system}";
    # With its context, a drvPath would make this check build the image.
    map (derivation: builtins.unsafeDiscardStringContext derivation.drvPath) (derivationsOf image);
in
pkgs.writeText "chalkos-k8s-arm64-eval" (
  lib.concatLines (lib.concatLists (lib.mapAttrsToList evaluate images))
)
