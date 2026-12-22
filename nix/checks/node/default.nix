# The VM check node: a control plane comes up from what chalkos-k8s prepares, and its kubelet
# registers with it.
#
# - The image's own renderer renders config.yaml into the output k8s-cluster.
# - test/nodecheck/materials creates the materials of a new cluster's control plane, in the form
#   chalkd grants them to k8s-prepare.
# - chalkos-k8s prepare writes the kubelet's files and the control plane's certificates. The node is
#   marked bootstrapped, so it also writes the static pods of etcd, the API server, the controller
#   manager and the scheduler.
# - containerd runs the pods from images imported from nix/testing, without network access.
# - The kubelet registers the Node r1. The check reads it with kubectl and the kubelet's
#   credentials.
#
# It uses one VM of 2 GiB.
{
  pkgs,
  lib,
  nixos,
  chalkos-k8s,
  images,
}:
let
  # The image with an extra test of config.yaml. The check uses that test's output k8s-cluster.
  tested = nixos.extendModules {
    modules = [
      {
        chalkos.tests.node = {
          node = "r1";
          config = ./config.yaml;
        };
      }
    ];
  };
  cluster = "${tested.config.system.build.chalkosTestResults}/node/outputs/k8s-cluster";
  facts = tested.config.environment.etc."chalkos/flavor-facts.json".source;
  kubelet = tested.config.chalkos.k8s.package;
  materials = pkgs.runCommand "chalkos-k8s-node-check-materials" { } ''
    ${
      chalkos-k8s.overrideAttrs {
        pname = "chalkos-k8s-node-check-materials";
        subPackages = [ "test/nodecheck/materials" ];
        meta.mainProgram = "materials";
      }
    }/bin/materials r1 $out
  '';
  # The images of the control plane's static pods and the pod sandbox, by the pinned references that
  # config.yaml uses.
  pinned = lib.filterAttrs (
    ref: _:
    lib.any (name: lib.hasPrefix name ref) [
      "registry.k8s.io/kube-apiserver:v1.37.3@"
      "registry.k8s.io/kube-controller-manager:v1.37.3@"
      "registry.k8s.io/kube-scheduler:v1.37.3@"
      "registry.k8s.io/etcd:"
      "registry.k8s.io/pause:"
    ]
  ) images.layouts;
  # Packs each image as an OCI archive. Its index names the manifest by tag and by digest, because
  # containerd's ctr import takes the image names from there.
  archive =
    ref: layout:
    let
      named = lib.head (lib.splitString "@" ref);
      # The name without its tag. None of these registries has a port.
      repo = lib.head (lib.splitString ":" named);
      digest = lib.last (lib.splitString "@" ref);
    in
    pkgs.runCommand "image.tar" { nativeBuildInputs = [ pkgs.jq ]; } ''
      cp -r --no-preserve=mode ${layout} layout
      jq --arg tag ${lib.escapeShellArg named} --arg digest ${lib.escapeShellArg "${repo}@${digest}"} \
        '.manifests = [.manifests[0] + {annotations: {"io.containerd.image.name": $tag}},
                       .manifests[0] + {annotations: {"io.containerd.image.name": $digest}}]' \
        layout/index.json >index.json
      mv index.json layout/index.json
      tar -C layout -cf $out .
    '';
  archives = lib.mapAttrsToList archive pinned;
  pause = lib.findFirst (ref: lib.hasPrefix "registry.k8s.io/pause:" ref) null (lib.attrNames pinned);
  run = "/run/k8s";
in
pkgs.testers.runNixOSTest {
  name = "chalkos-k8s-node";
  nodes.machine = {
    virtualisation.memorySize = 2048;
    virtualisation.cores = 2;
    virtualisation.diskSize = 4096;
    boot.kernelModules = [
      "overlay"
      "br_netfilter"
    ];
    boot.kernel.sysctl = {
      "net.ipv4.ip_forward" = 1;
      "net.bridge.bridge-nf-call-iptables" = 1;
      # The kubelet's protectKernelDefaults checks these values. On the image, node.nix and
      # chalkos's appliance set them.
      "vm.overcommit_memory" = 1;
      "vm.panic_on_oom" = 0;
      "kernel.panic" = 10;
      "kernel.panic_on_oops" = 1;
      "kernel.keys.root_maxkeys" = 1000000;
      "kernel.keys.root_maxbytes" = 25000000;
    };
    networking.firewall.enable = false;
    # The kubelet's config uses resolved's resolv.conf, because chalkos's nodes run resolved.
    services.resolved.enable = true;
    environment.systemPackages = [
      pkgs.kubectl
      pkgs.containerd
    ];
    environment.etc."chalkos/flavor-facts.json".source = facts;
    virtualisation.containerd = {
      enable = true;
      # The settings of containerd.nix without the CNI, which static pods do not need.
      settings = lib.mkForce {
        version = 4;
        plugins."io.containerd.cri.v1.images".pinned_images.sandbox = pause;
        plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc.options.SystemdCgroup = true;
      };
    };
    # Put the output k8s-cluster where chalkd keeps it on a node.
    systemd.tmpfiles.rules = [
      "d /run/chalkos/outputs 0755 root root -"
      "L+ /run/chalkos/outputs/k8s-cluster - - - - ${cluster}"
      "d ${run} 0755 root root -"
      "d /var/lib/k8s 0755 root root -"
    ];
    # The kubelet as in node.nix. The test starts it once the node is prepared.
    systemd.services.kubelet = {
      description = "Kubernetes kubelet";
      after = [ "containerd.service" ];
      path = [
        pkgs.util-linux
        pkgs.iproute2
      ];
      serviceConfig = {
        EnvironmentFile = [ "${run}/kubelet/flags" ];
        ExecStart = lib.concatStringsSep " " [
          "${kubelet}/bin/kubelet"
          "--config=${run}/kubelet/config.json"
          "--kubeconfig=${run}/kubelet/kubeconfig"
          "--cert-dir=/var/lib/kubelet/pki"
          "$KUBELET_ARGS"
        ];
        Restart = "always";
        RestartSec = 5;
      };
    };
  };
  testScript = ''
    machine.wait_for_unit("containerd.service")
    ${lib.concatMapStrings (a: ''
      machine.succeed("ctr -n k8s.io images import ${a}")
    '') archives}
    # Mark the control plane as bootstrapped, as k8s-agent's bootstrap does, so that prepare writes
    # the static pods.
    machine.succeed("touch /var/lib/k8s/bootstrapped")
    machine.succeed("CREDENTIALS_DIRECTORY=${materials} ${lib.getExe chalkos-k8s} prepare >&2")
    machine.succeed("test -f ${run}/manifests/kube-apiserver.json")
    machine.succeed("systemctl start kubelet.service")
    machine.wait_until_succeeds(
        "kubectl --kubeconfig ${run}/kubelet/kubeconfig get node r1 >&2", timeout=300
    )
  '';
}
