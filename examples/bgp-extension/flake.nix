{
  description = "A chalkos-k8s image with the BIRD BGP extension in place of FRR";

  # chalkos-k8s pins the chalkos whose lib builds and tests the image.
  inputs.chalkos-k8s.url = "github:chalkos-dev/chalkos-k8s/v0.15.3"; # x-release-please-version

  outputs =
    { self, chalkos-k8s, ... }:
    let
      inherit (chalkos-k8s.inputs) chalkos;
      system = "x86_64-linux";
      images = chalkos.lib.mkImages {
        # The commit the images are built from, which chalkctl shows beside an image's root hash.
        revision = self.rev or self.dirtyRev or null;
        images = [
          # --8<-- [start:bird-image]
          {
            name = "node-bird-metal";
            platform = "metal";
            modules = [
              chalkos-k8s.nixosModules.k8s
              { chalkos.k8s.bgp.enable = false; }
              ./extensions
            ];
          }
          # --8<-- [end:bird-image]
        ];
      };
    in
    {
      packages.${system}.node-bird-metal = images.node-bird-metal;
      nixosConfigurations = chalkos.lib.nixosOf images;
      # nix flake check: the image's tests, chalkos.tests, the extension's among them.
      checks.${system} = chalkos.lib.testsOf images;
    };
}
