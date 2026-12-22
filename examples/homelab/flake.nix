{
  description = "A chalkos-k8s home lab: a chalkos-router router and three Kubernetes nodes on an IPv6 fabric";

  # chalkos-k8s pins the chalkos release whose tools and lib build the images. It also pins
  # chalkos-router, whose module builds the router's image.
  inputs.chalkos-k8s.url = "github:chalkos-dev/chalkos-k8s/v0.15.2"; # x-release-please-version

  outputs =
    { self, chalkos-k8s, ... }:
    let
      inherit (chalkos-k8s.inputs) chalkos chalkos-router;
      system = "x86_64-linux";
      pkgs = chalkos.inputs.nixpkgs.legacyPackages.${system};
      # The router's image has the router flavor. The nodes' image has the k8s flavor, including its
      # BGP speaker. They contain no Bootstrap CA, so in maintenance mode they accept any client,
      # and chalkctl needs --insecure to reach them. Set bootstrapCA = ./bootstrap-ca.pem; to accept
      # only clients of that CA.
      images = chalkos.lib.mkImages {
        # chalkctl shows this commit next to an image's root hash.
        revision = self.rev or self.dirtyRev or null;
        images = [
          {
            name = "router-metal";
            platform = "metal";
            modules = [ chalkos-router.nixosModules.router ];
          }
          {
            name = "node-metal";
            platform = "metal";
            modules = [ chalkos-k8s.nixosModules.k8s ];
          }
        ];
      };
    in
    {
      # Build an image with nix build .#<image> -o images/<image>. chalkos.yaml expects the images
      # there. vm.sh and the USB stick take the installer's raw image and ISO from images/installer.
      packages.${system} = {
        inherit (images)
          router-metal
          node-metal
          installer
          ;
      };

      # The evaluated NixOS systems of the images, for building single parts such as an image's
      # schemas:
      # nix build .#nixosConfigurations.node-metal.config.system.build.chalkosSchemas
      nixosConfigurations = chalkos.lib.nixosOf images;

      # nix flake check runs the images' tests.
      checks.${system} = chalkos.lib.testsOf images;

      # nix develop provides chalkctl and chalkbuild from the chalkos release that chalkos-k8s pins,
      # and the other tools the guide uses.
      devShells.${system}.default = pkgs.mkShellNoCC {
        packages = [
          chalkos.packages.${system}.chalkctl
          chalkos.packages.${system}.chalkbuild
          pkgs.kubectl
          pkgs.jq
          pkgs.openssl
          pkgs.wireguard-tools
          # For the list of container images of the air-gapped lab.
          pkgs.yq-go
        ];
      };
    };
}
