# Builds only the kubelet of a release in releases.nix, from source. It uses nixpkgs's kubernetes
# package as the recipe, with the release's version and source. That recipe also builds docs, man
# pages, the pause binary and kubeadm's completions, and patches the addon manager. The kubelet
# needs none of this, and it may not work with other source trees, so it is left out. The build
# reads the version from the source, and the check at the end compares it.
{
  fetchFromGitHub,
  hash,
  kubernetes,
  runtimeShell,
  version,
}:
(kubernetes.override { components = [ "cmd/kubelet" ]; }).overrideAttrs {
  inherit version;
  src = fetchFromGitHub {
    owner = "kubernetes";
    repo = "kubernetes";
    tag = "v${version}";
    inherit hash;
  };
  outputs = [ "out" ];
  patches = [ ];
  buildPhase = ''
    runHook preBuild
    patchShebangs ./hack
    make "SHELL=${runtimeShell}" "WHAT=$WHAT"
    runHook postBuild
  '';
  installPhase = ''
    runHook preInstall
    install -D _output/local/go/bin/kubelet -t $out/bin
    runHook postInstall
  '';
  doInstallCheck = true;
  installCheckPhase = ''
    runHook preInstallCheck
    reported=$($out/bin/kubelet --version)
    if [ "$reported" != "Kubernetes v${version}" ]; then
      echo "error: the kubelet of Kubernetes ${version} reports $reported" >&2
      exit 1
    fi
    runHook postInstallCheck
  '';
}
