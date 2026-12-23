# Builds the arm64 images of one Kubernetes minor and verifies them. It needs an arm64 builder and
# boots nothing. All minors share the same modules, so CI builds the newest one, and arm64-eval
# evaluates the others.
{
  # nixpkgs for aarch64-linux, with chalkos's overlay.
  pkgs,
  chalkos,
  installer,
  metal,
  kvm,
  container,
}:
let
  # chalkos's own check of finished arm64 disks: the partition table, the EFI binaries, the store
  # and the A/B layout. chalkos does not export it in its lib, so this reads the file. An update of
  # chalkos that moves it fails here.
  disks =
    (import "${chalkos}/nix/checks/arm64.nix" {
      inherit pkgs;
      images = { inherit installer metal kvm; };
    }).arm64-images;
in
{
  arm64-images =
    pkgs.runCommand "chalkos-k8s-arm64-images"
      {
        nativeBuildInputs = [
          pkgs.chalkos.chalkbuild
          pkgs.jq
        ];
        inherit disks;
        # The image tests. The images share them, so the KVM image's are enough, as on x86-64.
        inherit (kvm) tests;
        layouts = [
          metal.oci
          kvm.oci
          container.oci
        ];
        inherit (kvm) containerDisk;
      }
      ''
        for layout in $layouts; do
          chalkbuild inspect --json "$layout" | tee report.json
          jq -e '.architecture == "arm64"' report.json >/dev/null
        done
        # The containerDisk is a plain OCI image, whose config names the architecture.
        blob() { echo "$containerDisk/blobs/''${1/://}"; }
        manifest=$(jq -er '.manifests[0].digest' "$containerDisk/index.json")
        config=$(jq -er .config.digest "$(blob "$manifest")")
        jq -e '.architecture == "arm64"' "$(blob "$config")" >/dev/null
        touch $out
      '';
}
