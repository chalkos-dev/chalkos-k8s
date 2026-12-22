# The container images the Kubernetes e2e tests serve from their own registry, so that they run
# without network access. kubernetes-images.json lists them. Each is fetched by the digest of its
# amd64 manifest and stored as an OCI layout with the original manifest. The test's registry
# therefore serves the same digests, and the nodes can pull the cluster's pinned references through
# the Mirror.
#
# The result is images.json, a map from reference to layout. A reference is <name>:<tag>@<digest>,
# or <name>:<tag> for images with pinned false, such as the workload's busybox. The attribute
# layouts has the same map for use in Nix.
#
# The control-plane images must follow the newest release of modules/k8s/releases.nix; the assertion
# below checks that. Images marked haStart are an earlier patch release. The HA test starts its
# cluster with them and then rolls out the newest through config.
{ pkgs, kubernetesReleases }:
let
  inherit (pkgs) lib;
  images = lib.importJSON ./kubernetes-images.json;
  imageLayout = import ./image-layout.nix { inherit pkgs; };
  layout =
    image:
    pkgs.runCommand "${baseNameOf image.name}-${image.tag}-oci"
      {
        nativeBuildInputs = [ imageLayout ];
        outputHashMode = "recursive";
        outputHashAlgo = "sha256";
        outputHash = image.hash;
        SSL_CERT_FILE = "${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt";
        impureEnvVars = lib.fetchers.proxyImpureEnvVars;
      }
      ''
        export HOME=$TMPDIR
        image-layout ${image.name}@${image.digest} $out
      '';
  # Images that do not fit the kubelet of the test images, which is the newest pinned release. The
  # components must have the same version. Those the HA test starts from must be an earlier patch
  # release of the same minor, which the skew rules allow for the API server.
  kubeletMinor = lib.last (lib.sort lib.versionOlder (lib.attrNames kubernetesReleases));
  kubelet = kubernetesReleases.${kubeletMinor}.version;
  stale = map (image: "${image.name}:${image.tag}") (
    builtins.filter (
      image:
      lib.hasPrefix "registry.k8s.io/kube-" image.name
      && (
        if image.haStart or false then
          lib.versions.majorMinor (lib.removePrefix "v" image.tag) != kubeletMinor
          || builtins.compareVersions (lib.removePrefix "v" image.tag) kubelet >= 0
        else
          image.tag != "v${kubelet}"
      )
    ) images
  );
in
assert lib.assertMsg (stale == [ ])
  "nix/testing/kubernetes-images.json pins ${toString stale}, but the test images' kubelet is ${kubelet}: the cluster's components follow it, and those the HA test starts from are an earlier patch release of ${kubeletMinor}; run nix run .#update-pins";
let
  # Each image's layout, by its reference.
  layouts = builtins.listToAttrs (
    map (image: {
      name = "${image.name}:${image.tag}" + lib.optionalString (image.pinned or true) "@${image.digest}";
      value = layout image;
    }) images
  );
in
pkgs.writeTextDir "images.json" (builtins.toJSON layouts) // { inherit layouts; }
