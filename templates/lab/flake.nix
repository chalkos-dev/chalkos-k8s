{
  description = "A chalkos-k8s lab cluster that chalklab runs on this machine";

  # chalkos-k8s also pins the version of chalkos whose tools and lib are used here.
  inputs.chalkos-k8s.url = "github:chalkos-dev/chalkos-k8s/v0.15.2"; # x-release-please-version

  outputs =
    { self, chalkos-k8s, ... }:
    let
      inherit (chalkos-k8s.inputs) chalkos;
      system = "x86_64-linux";
      pkgs = chalkos.inputs.nixpkgs.legacyPackages.${system};
      # The image both nodes run. cp1's Node document makes it the control plane. The image's
      # Bootstrap CA is the cluster CA from lab.pub.json, the public part of the secrets that
      # chalkctl gen secrets writes. In maintenance mode it therefore accepts only the cluster's
      # clients.
      images = chalkos.lib.mkImages {
        bootstrapCA = ./bootstrap-ca.pem;
        # The commit the images are built from. chalkctl shows it beside an image's root hash.
        revision = self.rev or self.dirtyRev or null;
        images = [
          {
            name = "k8s-kvm";
            platform = "kvm";
            modules = [ chalkos-k8s.nixosModules.k8s ];
          }
        ];
      };
    in
    {
      # nix build .#k8s-kvm -o images/k8s-kvm: the image, where chalkos.yaml expects it.
      packages.${system}.k8s-kvm = images.k8s-kvm;

      # The image's evaluated NixOS system. Its build outputs can be built on their own, for example
      # the image's schemas:
      # nix build .#nixosConfigurations.k8s-kvm.config.system.build.chalkosSchemas
      nixosConfigurations = chalkos.lib.nixosOf images;

      # nix flake check runs the image's tests, chalkos.tests.
      checks.${system} = chalkos.lib.testsOf images;

      # nix develop provides chalklab and chalkctl from the chalkos that chalkos-k8s pins, kubectl
      # and jq.
      devShells.${system}.default = pkgs.mkShellNoCC {
        packages = [
          chalkos.packages.${system}.chalklab
          chalkos.packages.${system}.chalkctl
          pkgs.kubectl
          pkgs.jq
        ];
      };
    };
}
