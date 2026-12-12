{
  description = "chalkos-k8s: the Kubernetes flavor of chalkos, which builds API-driven, immutable Linux distributions from NixOS modules";

  # chalkos pinned to a release, and its nixpkgs, which chalkos-k8s's images and programs build
  # with. chalkos-router, the router flavor, pinned to a release too: its FRR module and its Go
  # packages of FRR's config and status serve the BGP of chalkos-k8s, on the same chalkos.
  # go.mod requires the same versions once a package of chalkos-k8s imports them; they move
  # together.
  inputs.chalkos.url = "github:chalkos-dev/chalkos/v0.36.0";
  inputs.chalkos-router.url = "github:chalkos-dev/chalkos-router/v0.16.0";
  inputs.chalkos-router.inputs.chalkos.follows = "chalkos";
  inputs.nixpkgs.follows = "chalkos/nixpkgs";

  outputs =
    {
      self,
      chalkos,
      chalkos-router,
      nixpkgs,
      ...
    }:
    let
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system}.extend chalkos.overlays.default;
      chalkos-k8s = pkgs.callPackage ./nix/packages/chalkos-k8s.nix { };
      chalkos-k8s-hooks = pkgs.callPackage ./nix/packages/chalkos-k8s-hooks.nix { };
      chalkos-k8s-registry = pkgs.callPackage ./nix/packages/chalkos-k8s-registry.nix { };
      # The documentation site of docs/, published at k8s.chalkos.dev.
      docs = import ./nix/docs { inherit pkgs chalkos; };
      # The page of the image options, generated from the newest minor's KVM image.
      image-options-doc = import ./nix/docs/image-options.nix {
        inherit pkgs;
        nixos = self.nixosConfigurations.${imageName newest "kvm"};
      };
      inherit (pkgs) lib;
      releases = import ./modules/k8s/releases.nix;
      minors = lib.attrNames releases;
      newest = lib.last (lib.sort lib.versionOlder minors);
      # The images of every Kubernetes minor of releases.nix and every platform, such as
      # k8s-1-37-kvm: an image's name takes no dot. A container image, such as
      # k8s-1-37-container, runs as a Docker container for tests and labs, which releases leave
      # out.
      imageName = minor: platform: "k8s-${lib.replaceStrings [ "." ] [ "-" ] minor}-${platform}";
      platforms = [
        "kvm"
        "metal"
        "container"
      ];
      # Each image as mkImages takes it.
      imageList = lib.concatMap (
        minor:
        map (platform: {
          name = imageName minor platform;
          inherit platform;
          modules = [
            self.nixosModules.k8s
            { chalkos.k8s.version = minor; }
          ];
        }) platforms
      ) minors;
      images = chalkos.lib.mkImages {
        revision = self.rev or self.dirtyRev or null;
        images = imageList;
      };
      # The container images the VM checks and the e2e tests serve offline, as OCI layouts.
      kubernetesImages = import ./nix/testing/kubernetes-images.nix {
        inherit pkgs;
        kubernetesReleases = releases;
      };
      # The container test's program, image and registry: nix run .#container-test runs the newest
      # minor's container image in Docker, outside the Nix sandbox.
      containerTest = import ./nix/container-test.nix {
        inherit
          pkgs
          lib
          chalkos-k8s
          kubernetesImages
          ;
        chalkctl = chalkos.packages.${system}.chalkctl;
        image = images.${imageName newest "container"};
      };
      # The kubelet of each release, built from its source, such as kubelet-1-37.
      kubelets = lib.mapAttrs' (
        minor: r:
        lib.nameValuePair "kubelet-${lib.replaceStrings [ "." ] [ "-" ] minor}" (
          pkgs.callPackage ./modules/k8s/kubelet.nix { inherit (r) version hash; }
        )
      ) releases;
    in
    {
      # The flavor, with chalkos-router's FRR, which its BGP runs.
      # nix flake init -t github:chalkos-dev/chalkos-k8s#lab: a control plane and a worker that
      # chalklab runs as VMs; #cluster-metal: three control planes on real machines.
      templates = {
        lab = {
          path = ./templates/lab;
          description = "A chalkos-k8s cluster of a control plane and a worker that chalklab runs on this machine";
        };
        cluster-metal = {
          path = ./templates/cluster-metal;
          description = "A chalkos-k8s cluster of three control planes on real machines";
        };
      };

      nixosModules.k8s = {
        imports = [
          ./modules/k8s
          chalkos-router.nixosModules.frr
        ];
      };

      packages.${system} =
        images
        // kubelets
        // {
          inherit
            chalkos-k8s
            chalkos-k8s-hooks
            chalkos-k8s-registry
            docs
            image-options-doc
            ;
          # Every release's kubelet: nix build .#kubelet-releases.
          kubelet-releases = pkgs.linkFarm "kubelet-releases" (
            lib.mapAttrsToList (name: path: { inherit name path; }) kubelets
          );
        };

      # The image's evaluated NixOS system, whose parts build on their own, such as its schemas:
      # nix build .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalkosSchemas
      nixosConfigurations = chalkos.lib.nixosOf images;

      # nix flake check: the tests of the newest minor's KVM image, which every image shares, the
      # strict docs build, the lint and the features' evaluation.
      checks.${system} = {
        ${imageName newest "kvm"} = (chalkos.lib.testsOf images).${imageName newest "kvm"};
        # The strict build of the documentation site.
        inherit docs;
        # docs/reference/image-options.md is the page the options give.
        image-options =
          pkgs.runCommand "chalkos-k8s-image-options" { nativeBuildInputs = [ pkgs.diffutils ]; }
            ''
              diff -u ${./docs/reference/image-options.md} ${image-options-doc} || {
                echo "error: docs/reference/image-options.md differs from the options; copy it again" >&2
                exit 1
              }
              touch $out
            '';
        # The templates' and examples' flakes evaluate against this one.
        templates = import ./nix/checks/templates.nix {
          inherit (pkgs) lib;
          inherit pkgs self chalkos;
          flakes = [
            ./templates/lab
            ./templates/cluster-metal
            ./examples/homelab
            ./examples/bgp-extension
          ];
        };
      }
      // import ./nix/checks {
        inherit pkgs chalkos-k8s;
        inherit (self) outPath;
        schemas = self.nixosConfigurations.${imageName newest "kvm"}.config.system.build.chalkosSchemas;
      }
      // import ./nix/checks/features.nix {
        inherit pkgs chalkos;
        k8s = self.nixosModules.k8s;
      };

      # The images a release publishes, as nix/release.nix describes them: those of metal and KVM.
      releaseImages.${system} = import ./nix/release.nix {
        inherit self lib chalkos;
        images = builtins.filter (i: i.platform != "container") imageList;
      };

      apps.${system} = {
        container-test = {
          type = "app";
          meta.description = "Bring a cluster of a control plane and a worker up in Docker containers and run a pod";
          program = lib.getExe containerTest;
        };
        # nix run .#govulncheck: chalkos's govulncheck, with the Go release chalkos's go.mod
        # names, which go.mod here follows; it checks the Go code of the working directory.
        govulncheck = chalkos.apps.${system}.govulncheck;
        # nix run .#update-pins: after a change of a version in releases.nix, sets the hash of
        # each release's source.
        update-pins = {
          type = "app";
          meta.description = "Set the hashes of the Kubernetes releases' sources after a change of releases.nix";
          program = lib.getExe (
            pkgs.writeShellApplication {
              name = "update-pins";
              runtimeInputs = [
                pkgs.jq
                pkgs.nix
              ];
              text = builtins.readFile ./nix/update-pins.sh;
            }
          );
        };
      };

      # The checks that boot a VM and the end-to-end checks, which nix flake check leaves out and
      # CI's labels select: nix build .#vmChecks.node, .#vmChecks.registry, .#vmChecks.bgp,
      # .#e2e.cluster or .#e2e.bgp.
      legacyPackages.${system} = {
        vmChecks.node = import ./nix/checks/node {
          inherit pkgs lib chalkos-k8s;
          nixos = self.nixosConfigurations.${imageName newest "kvm"};
          images = kubernetesImages;
        };
        vmChecks.bgp = import ./nix/checks/bgp {
          inherit pkgs lib chalkos-k8s;
          nixos = self.nixosConfigurations.${imageName newest "kvm"};
        };
        vmChecks.registry = import ./nix/checks/registry {
          inherit pkgs lib chalkos-k8s;
          images = kubernetesImages;
        };
        e2e = import ./nix/e2e.nix {
          inherit
            pkgs
            chalkos
            chalkos-k8s
            ;
          # The newest minor's KVM image, with the test secrets' cluster CAs as its Bootstrap CA,
          # which the e2e tests install the nodes with.
          image =
            (chalkos.lib.mkImages {
              bootstrapCA = ./test/fixtures/secrets/bootstrap-ca.pem;
              revision = self.rev or self.dirtyRev or null;
              images = builtins.filter (i: i.name == imageName newest "kvm") imageList;
            }).${imageName newest "kvm"};
          # chalkos-router's router image with the same Bootstrap CA, whose bundle holds the CA of
          # the cluster net, of the router that TestKubernetesBGP peers with.
          routerImage =
            (chalkos.lib.mkImages {
              bootstrapCA = ./test/fixtures/secrets/bootstrap-ca.pem;
              revision = self.rev or self.dirtyRev or null;
              images = [
                {
                  name = "router-kvm";
                  platform = "kvm";
                  modules = [ chalkos-router.nixosModules.router ];
                }
              ];
            }).router-kvm;
          inherit kubernetesImages;
        };
      };

      devShells.${system}.default = pkgs.mkShell {
        packages = [
          pkgs.chalkos.go
          pkgs.chalkos.go.tools.gopls.latest
          pkgs.nixfmt
          pkgs.deadnix
        ];
      };

      formatter.${system} = pkgs.nixfmt-tree;
    };
}
