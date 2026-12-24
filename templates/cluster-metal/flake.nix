{
  description = "A chalkos-k8s cluster of three control planes on real machines";

  # chalkos-k8s also pins the version of chalkos whose tools and lib are used here.
  inputs.chalkos-k8s.url = "github:chalkos-dev/chalkos-k8s/v0.16.0"; # x-release-please-version

  outputs =
    { self, chalkos-k8s, ... }:
    let
      inherit (chalkos-k8s.inputs) chalkos;
      system = "x86_64-linux";
      pkgs = chalkos.inputs.nixpkgs.legacyPackages.${system};
      # The image that every node runs, for bare metal, and its installer. Their Bootstrap CA is the
      # cluster CA from cluster.pub.json, the public part of the secrets that chalkctl gen secrets
      # writes. A machine that waits in the installer therefore accepts only the cluster's clients.
      images = chalkos.lib.mkImages {
        bootstrapCA = ./bootstrap-ca.pem;
        # The commit the images are built from. chalkctl shows it beside an image's root hash.
        revision = self.rev or self.dirtyRev or null;
        images = [
          {
            name = "node-metal";
            platform = "metal";
            modules = [ chalkos-k8s.nixosModules.k8s ];
          }
        ];
      };
    in
    {
      # nix build .#node-metal -o images/node-metal: the image, where chalkos.yaml expects it.
      # nix build .#installer -o installer: the installer's raw image and ISO.
      packages.${system} = {
        inherit (images) node-metal installer;
      };

      # The image's evaluated NixOS system. Its build outputs can be built on their own, for example
      # the image's schemas:
      # nix build .#nixosConfigurations.node-metal.config.system.build.chalkosSchemas
      nixosConfigurations = chalkos.lib.nixosOf images;

      # nix flake check runs the image's tests, chalkos.tests.
      checks.${system} = chalkos.lib.testsOf images;

      # nix develop provides chalkctl and chalkbuild from the chalkos that chalkos-k8s pins,
      # kubectl, and jq for the JSON of chalkctl's diagnostics.
      devShells.${system}.default = pkgs.mkShellNoCC {
        packages = [
          chalkos.packages.${system}.chalkctl
          chalkos.packages.${system}.chalkbuild
          pkgs.kubectl
          pkgs.jq
        ];
      };
    };
}
