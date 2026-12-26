# The comments # --8<-- mark the section the docs include.

# Prepares the node and runs its kubelet. k8s-prepare picks the node's addresses and writes the
# kubelet's files. On a control plane it also writes the control plane's certificates and static
# pods. It works from the output k8s-cluster and the materials it is granted. Without a cluster it
# has nothing to prepare and succeeds: there is no kubeconfig, and the kubelet does not start.
{
  chalkos-k8s,
  config,
  lib,
  pkgs,
  rootSandbox,
  ...
}:
let
  kubelet = pkgs.chalkos.trimPackage {
    from = config.chalkos.k8s.package;
    pname = "kubelet";
    keep = [ "kubelet" ];
  };
  run = "/run/k8s";
  units = [
    "k8s-prepare.service"
    "kubelet.service"
  ];
in
{
  assertions = [
    {
      assertion = toString (config.boot.kernel.sysctl."vm.memfd_noexec" or 0) != "2";
      message = "vm.memfd_noexec is ${
        toString config.boot.kernel.sysctl."vm.memfd_noexec"
      }; k8s images need it at most 1, as runc may run containers from a memfd";
    }
  ];

  boot.kernelModules = [
    "overlay"
    "br_netfilter"
    "vxlan"
  ];
  # kube-proxy needs bridged packets to pass through iptables. The other values are what the
  # kubelet's protectKernelDefaults checks; chalkos already sets kernel.panic and
  # kernel.panic_on_oops. These are kernel-wide, so on the container platform the host has to set
  # them (docs/guides/containers.md). There the image sets only the sysctls of its network
  # namespace.
  boot.kernel.sysctl = lib.mkMerge [
    {
      "net.bridge.bridge-nf-call-iptables" = 1;
      "net.bridge.bridge-nf-call-ip6tables" = 1;
    }
    (lib.mkIf (config.chalkos.platform.name != "container") {
      "vm.overcommit_memory" = 1;
      "vm.panic_on_oom" = 0;
      "kernel.keys.root_maxkeys" = 1000000;
      "kernel.keys.root_maxbytes" = 25000000;
    })
  ];

  # All the materials k8s-prepare may read. A unit is only granted those the node holds: a control
  # plane has all of them, a worker only the trust and its kubelet client certificate.
  chalkos.secrets.grantTo."k8s-prepare.service" = [
    "ca"
    "frontProxyCA"
    "etcdCA"
    "kubeletServingCA"
    "serviceAccountKey"
    "encryptionKey"
    "kubeletClient"
  ];

  systemd.services.k8s-prepare = {
    description = "Prepare the node's Kubernetes certificates and configuration";
    wantedBy = [ "multi-user.target" ];
    wants = [ "chalkos-node-addresses.target" ];
    after = [
      "chalkos-config.service"
      "local-fs.target"
      "chalkos-node-addresses.target"
    ];
    before = [ "kubelet.service" ];
    # No condition on the node's cluster: a unit with an unmet condition stays inactive, and the
    # health check of the boot requires this one to be active (healthUnits below).
    #
    # The unit reads the node's addresses over netlink, which needs no capability; firewall.nix adds
    # the one for the VXLAN table. The kubelet's client certificate goes to /var/lib/kubelet/pki,
    # which may not exist yet, and everything else to the state and runtime directories. The - lets
    # the unit start and write prepare.error even if /var/lib/kubelet is missing.
    serviceConfig = rootSandbox // {
      RestrictAddressFamilies = [
        "AF_UNIX"
        "AF_NETLINK"
      ];
      ReadWritePaths = [ "-/var/lib/kubelet" ];
      Type = "oneshot";
      RemainAfterExit = true;
      ExecStart = "${lib.getExe chalkos-k8s} prepare";
      StateDirectory = "k8s";
      RuntimeDirectory = "k8s";
      RuntimeDirectoryPreserve = true;
    };
  };

  chalkos.storage.execPaths."/var/lib/kubelet".dev = true;
  # Runtime files of k8s-prepare and k8s-registry-credentials.
  systemd.tmpfiles.rules = [ "d ${run} 0755 root root -" ];

  systemd.services.kubelet = {
    description = "Kubernetes kubelet";
    wantedBy = [ "multi-user.target" ];
    wants = [
      "containerd.service"
      "network-online.target"
      "k8s-registry-credentials.service"
    ];
    requires = [ "k8s-prepare.service" ];
    after = [
      "containerd.service"
      "k8s-prepare.service"
      "k8s-registry-credentials.service"
      "network-online.target"
    ];
    unitConfig = {
      # --8<-- [start:kubelet-condition]
      # k8s-prepare removes the kubeconfig of a node that left its cluster. Checking the cluster
      # output as well keeps the kubelet from starting again before that.
      ConditionPathExists = [
        "/run/chalkos/outputs/k8s-cluster/cluster.json"
        "${run}/kubelet/kubeconfig"
      ];
      # --8<-- [end:kubelet-condition]
      RequiresMountsFor = [
        "/var/lib/etcd"
        "/var/lib/kubelet"
      ];
    };
    path = [
      pkgs.util-linux
      pkgs.iproute2
    ];
    serviceConfig = {
      EnvironmentFile = [
        "${run}/kubelet/flags"
        "-${run}/credential-provider/flags"
      ];
      ExecStart = lib.concatStringsSep " " [
        "${kubelet}/bin/kubelet"
        "--config=${run}/kubelet/config.json"
        "--kubeconfig=${run}/kubelet/kubeconfig"
        "--cert-dir=/var/lib/kubelet/pki"
        "$KUBELET_CREDENTIAL_PROVIDER_ARGS"
        "$KUBELET_ARGS"
      ];
      Restart = "always";
      RestartSec = 10;
    };
    startLimitIntervalSec = 0;
  };

  # A change of the cluster, the node's settings or the materials prepares the node again and
  # restarts the kubelet. If that fails, the hint shows the error of k8s-prepare.
  chalkos.effects =
    let
      effect = {
        restart = units;
        start = true;
        hint = {
          text = "the node runs no kubelet: preparation failed";
          file = "${run}/prepare.error";
        };
      };
    in
    {
      k8s-node = effect // {
        outputs = [ "k8s-cluster" ];
        # The control plane's ports and etcd's directory must be ready before the kubelet starts.
        after = [ "controlplane-ports" ];
      };
      k8s-materials = effect // {
        when = "facts.materials != oldFacts.materials";
      };
    };

  chalkos.upgrade.healthUnits = [ "k8s-prepare.service" ];
}
