{
  description = "A chalkos-k8s lab cluster that chalklab runs on this machine";

  # chalkos-k8s pins the chalkos whose tools and lib build and run the cluster.
  inputs.chalkos-k8s.url = "github:chalkos-dev/chalkos-k8s/v0.15.2"; # x-release-please-version

  outputs =
    { self, chalkos-k8s, ... }:
    let
      inherit (chalkos-k8s.inputs) chalkos;
      system = "x86_64-linux";
      pkgs = chalkos.inputs.nixpkgs.legacyPackages.${system};
      # The image both nodes run; cp1's Node document makes it the control plane. Its Bootstrap CA
      # is the cluster CA of lab.pub.json, the public part of the secrets chalkctl gen secrets
      # writes, so in maintenance mode it accepts only the cluster's clients.
      images = chalkos.lib.mkImages {
        bootstrapCA = ./bootstrap-ca.pem;
        # The commit the images are built from, which chalkctl shows beside an image's root hash.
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
      # nix build .#k8s-kvm -o images/k8s-kvm: the image where the cluster files, chalkos.yaml,
      # point.
      packages.${system}.k8s-kvm = images.k8s-kvm;

      # The image's evaluated NixOS system, whose build outputs a guide builds on its own, such as
      # the image's schemas:
      # nix build .#nixosConfigurations.k8s-kvm.config.system.build.chalkosSchemas
      nixosConfigurations = chalkos.lib.nixosOf images;

      # nix flake check: the image's tests, chalkos.tests.
      checks.${system} = chalkos.lib.testsOf images;

      # nix develop: chalklab and chalkctl of the chalkos that chalkos-k8s pins, kubectl and jq.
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
