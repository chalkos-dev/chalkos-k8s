{
  description = "chalkos-k8s: the Kubernetes flavor of chalkos, which builds API-driven, immutable Linux distributions from NixOS modules";

  # chalkos-k8s builds on a release of chalkos and uses the same nixpkgs. chalkos-router provides
  # FRR for BGP: its NixOS module and the Go packages for FRR's config and status.
  #
  # go.mod requires the same versions of both. Update them together with
  # .github/scripts/bump-upstream.sh.
  inputs.chalkos.url = "github:chalkos-dev/chalkos/v0.41.0";
  inputs.chalkos-router.url = "github:chalkos-dev/chalkos-router/v0.18.2";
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
      # The images and programs are built for both systems. Development, the documentation and the
      # checks that boot VMs are for x86-64 only.
      system = "x86_64-linux";
      armSystem = "aarch64-linux";
      pkgsFor = system: nixpkgs.legacyPackages.${system}.extend chalkos.overlays.default;
      pkgs = pkgsFor system;
      armPkgs = pkgsFor armSystem;
      # The flavor's programs, built with the given nixpkgs.
      programsFor = pkgs: {
        chalkos-k8s = pkgs.callPackage ./nix/packages/chalkos-k8s.nix { };
        chalkos-k8s-hooks = pkgs.callPackage ./nix/packages/chalkos-k8s-hooks.nix { };
        chalkos-k8s-registry = pkgs.callPackage ./nix/packages/chalkos-k8s-registry.nix { };
      };
      inherit (programsFor pkgs) chalkos-k8s;
      # The documentation site, published at k8s.chalkos.dev.
      docs = import ./nix/docs { inherit pkgs chalkos; };
      # The reference page of the image options, generated from the newest minor's KVM image.
      image-options-doc = import ./nix/docs/image-options.nix {
        inherit pkgs;
        nixos = self.nixosConfigurations.${imageName newest "kvm"};
      };
      inherit (pkgs) lib;
      releases = import ./modules/k8s/releases.nix;
      minors = lib.attrNames releases;
      newest = lib.last (lib.sort lib.versionOlder minors);
      # There is an image for every Kubernetes minor of releases.nix and every platform, such as
      # k8s-1-37-kvm. Image names cannot contain dots. The container images run as Docker
      # containers, for tests and labs.
      imageName = minor: platform: "k8s-${lib.replaceStrings [ "." ] [ "-" ] minor}-${platform}";
      platforms = [
        "kvm"
        "metal"
        "container"
      ];
      # The images in the form mkImages takes.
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
      imagesFor =
        system:
        chalkos.lib.mkImages {
          inherit system;
          revision = self.rev or self.dirtyRev or null;
          images = imageList;
        };
      images = imagesFor system;
      armImages = imagesFor armSystem;
      # The newest minor's KVM image for the e2e tests, with further modules. Its Bootstrap CA holds
      # the cluster CAs of the test secrets.
      e2eImage =
        modules:
        (chalkos.lib.mkImages {
          bootstrapCA = ./test/fixtures/secrets/bootstrap-ca.pem;
          revision = self.rev or self.dirtyRev or null;
          images = map (image: image // { modules = image.modules ++ modules; }) (
            builtins.filter (i: i.name == imageName newest "kvm") imageList
          );
        }).${imageName newest "kvm"};
      # The container images the VM checks and the e2e tests serve offline, as OCI layouts.
      kubernetesImages = import ./nix/testing/kubernetes-images.nix {
        inherit pkgs;
        kubernetesReleases = releases;
      };
      # nix run .#container-test starts a cluster from the newest minor's container image. It needs
      # Docker, so it runs outside the Nix sandbox.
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
      # The kubelet of each release, built from source, such as kubelet-1-37.
      kubeletsFor =
        pkgs:
        lib.mapAttrs' (
          minor: r:
          lib.nameValuePair "kubelet-${lib.replaceStrings [ "." ] [ "-" ] minor}" (
            pkgs.callPackage ./modules/k8s/kubelet.nix { inherit (r) version hash; }
          )
        ) releases;
      # The packages that both systems have.
      packagesFor =
        pkgs: images:
        let
          kubelets = kubeletsFor pkgs;
        in
        images
        // kubelets
        // programsFor pkgs
        // {
          # All kubelets at once: nix build .#kubelet-releases.
          kubelet-releases = pkgs.linkFarm "kubelet-releases" (
            lib.mapAttrsToList (name: path: { inherit name path; }) kubelets
          );
        };
      # The images a release builds for the system; see nix/release.nix.
      releaseImagesFor =
        system:
        import ./nix/release.nix {
          inherit
            self
            lib
            chalkos
            system
            ;
          images = imageList;
        };
    in
    {
      # Create a project from a template with nix flake init -t github:chalkos-dev/chalkos-k8s#lab.
      # lab has a control plane and a worker that chalklab runs as VMs. cluster-metal has three
      # control planes on real machines.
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

      # The flavor. Its BGP runs the FRR of chalkos-router.
      nixosModules.k8s = {
        imports = [
          ./modules/k8s
          chalkos-router.nixosModules.frr
        ];
      };

      packages.${system} = packagesFor pkgs images // {
        inherit docs image-options-doc;
      };
      packages.${armSystem} = packagesFor armPkgs armImages;

      # The evaluated NixOS systems of the x86-64 images, for building single parts such as an
      # image's schemas:
      # nix build .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalkosSchemas
      nixosConfigurations = chalkos.lib.nixosOf images;

      # nix flake check tests only the newest minor's KVM image, because all images share the same
      # tests.
      checks.${system} = {
        ${imageName newest "kvm"} = (chalkos.lib.testsOf images).${imageName newest "kvm"};
        # A strict build, which fails on warnings such as broken links.
        inherit docs;
        # Checks that docs/reference/image-options.md matches the options.
        image-options =
          pkgs.runCommand "chalkos-k8s-image-options" { nativeBuildInputs = [ pkgs.diffutils ]; }
            ''
              diff -u ${./docs/reference/image-options.md} ${image-options-doc} || {
                echo "error: docs/reference/image-options.md differs from the options; copy it again" >&2
                exit 1
              }
              touch $out
            '';
        # Compares the group of the admin kubeconfigs with the group that the add-ons bind.
        cluster-admin-group = import ./nix/checks/cluster-admin-group.nix {
          inherit pkgs;
          inherit (self.nixosConfigurations.${imageName newest "kvm"}) config;
        };
        # Evaluates the arm64 release images, which need an arm64 builder to be built.
        arm64-eval = import ./nix/checks/arm64-eval.nix {
          inherit pkgs;
          images = self.releaseImages.${armSystem};
        };
        # Evaluates the flakes of the templates and examples against this one.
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
        vmPackages = self.legacyPackages.${system};
        schemas = self.nixosConfigurations.${imageName newest "kvm"}.config.system.build.chalkosSchemas;
        orchestration =
          self.nixosConfigurations.${imageName newest "kvm"}.config.system.build.chalkosOrchestrationSource;
      }
      // import ./nix/checks/features.nix {
        inherit pkgs chalkos;
        inherit (self) outPath;
        k8s = self.nixosModules.k8s;
      }
      // {
        # Checks that the registry hooks can see whether the node serves the cluster registry.
        registry-hooks = import ./nix/checks/registry-hooks.nix {
          inherit pkgs;
          inherit (self.nixosConfigurations.${imageName newest "kvm"}) config;
        };
      };

      # Builds the newest minor's arm64 images and verifies them, on an arm64 builder.
      checks.${armSystem} = import ./nix/checks/arm64.nix {
        pkgs = armPkgs;
        inherit chalkos;
        inherit (armImages) installer;
        metal = armImages.${imageName newest "metal"};
        kvm = armImages.${imageName newest "kvm"};
        container = armImages.${imageName newest "container"};
      };

      # The images of a release, by system. .github/workflows/release.yml publishes those of all
      # systems.
      releaseImages = lib.genAttrs [ system armSystem ] releaseImagesFor;

      apps.${system} = {
        container-test = {
          type = "app";
          meta.description = "Test a cluster of a control plane and a worker in Docker containers";
          program = lib.getExe containerTest;
        };
        # Checks the Go code of the working directory. chalkos's app fits because both go.mod files
        # use the same Go release.
        govulncheck = chalkos.apps.${system}.govulncheck;
        # Run nix run .#update-pins after changing a version in releases.nix.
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

      # The checks that boot VMs are not part of nix flake check. CI selects them by label. Build
      # one with nix build .#vmChecks.<name> or .#e2e.<name>, such as .#e2e.cluster.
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
          nixos = self.nixosConfigurations.${imageName newest "kvm"};
          images = kubernetesImages;
        };
        e2e = import ./nix/e2e.nix {
          inherit
            pkgs
            chalkos
            chalkos-k8s
            ;
          # The newest minor's KVM image, which the e2e tests install on the nodes.
          image = e2eImage [ ];
          # The same image, naming flannel as the cluster's CNI, so that the gate node-ready also
          # waits for flannel's pod. TestKubernetesReboot runs it. The images of
          # TestKubernetesWithoutKubeProxy need equal orchestration descriptors, and this setting
          # changes the descriptor.
          cniGateImage = e2eImage [ { chalkos.k8s.cni.daemonSets = [ "kube-flannel/kube-flannel-ds" ]; } ];
          # The same image without kube-proxy, to which TestKubernetesWithoutKubeProxy switches.
          withoutKubeProxyImage = e2eImage [ { chalkos.k8s.kubeProxy.enable = false; } ];
          # That image again, claiming a kubelet of the next minor, though the program is the same.
          # chalkctl plans an upgrade by the version in the image's facts. No node ever gets this
          # image, because the upgrade to it must be refused.
          nextMinorImage = e2eImage [
            { chalkos.k8s.kubeProxy.enable = false; }
            (
              { options, ... }:
              {
                chalkos.k8s.package = options.chalkos.k8s.package.default // {
                  version = "${lib.versions.major newest}.${toString (lib.toInt (lib.versions.minor newest) + 1)}.0";
                };
              }
            )
          ];
          # chalkos-router's router image, which TestKubernetesBGP peers with. Its Bootstrap CA
          # bundle includes the CA of the router's cluster, net.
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
          pkgs.iproute2
          pkgs.nftables
          pkgs.nixfmt
          pkgs.deadnix
        ];
      };

      formatter.${system} = pkgs.nixfmt-tree;
    };
}
