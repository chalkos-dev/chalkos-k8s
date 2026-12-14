{
  description = "A chalkos-k8s home lab: a chalkos-router router and three Kubernetes nodes on an IPv6 fabric";

  # chalkos-k8s pins the chalkos whose tools and lib build the images, and chalkos-router, whose
  # router module builds the router's image.
  inputs.chalkos-k8s.url = "github:chalkos-dev/chalkos-k8s/v0.15.2"; # x-release-please-version

  outputs =
    { self, chalkos-k8s, ... }:
    let
      inherit (chalkos-k8s.inputs) chalkos chalkos-router;
      system = "x86_64-linux";
      pkgs = chalkos.inputs.nixpkgs.legacyPackages.${system};
      # The router's image carries the router flavor, and the nodes' image the k8s flavor with its
      # BGP speaker. They carry no Bootstrap CA, so in maintenance mode they accept any client, and
      # chalkctl reaches them with --insecure. bootstrapCA = ./bootstrap-ca.pem; would make them
      # accept only clients of that CA.
      images = chalkos.lib.mkImages {
        # The commit the images are built from, which chalkctl shows beside an image's root hash.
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
      # nix build .#<image> -o images/<image>: the images where the cluster files, chalkos.yaml,
      # point, and the installer's raw image and ISO, which vm.sh and the USB stick take from
      # images/installer.
      packages.${system} = {
        inherit (images)
          router-metal
          node-metal
          installer
          ;
      };

      # The images' evaluated NixOS systems, whose build outputs a guide builds on their own, such
      # as an image's schemas:
      # nix build .#nixosConfigurations.node-metal.config.system.build.chalkosSchemas
      nixosConfigurations = chalkos.lib.nixosOf images;

      # nix flake check: the images' tests, chalkos.tests.
      checks.${system} = chalkos.lib.testsOf images;

      # nix develop: chalkctl and chalkbuild of the chalkos that chalkos-k8s pins, and the other
      # tools the guide runs.
      devShells.${system}.default = pkgs.mkShellNoCC {
        packages = [
          chalkos.packages.${system}.chalkctl
          chalkos.packages.${system}.chalkbuild
          pkgs.kubectl
          pkgs.jq
          pkgs.openssl
          pkgs.wireguard-tools
          # The air-gapped lab lists the cluster's container images with yq.
          pkgs.yq-go
        ];
      };
    };
}
