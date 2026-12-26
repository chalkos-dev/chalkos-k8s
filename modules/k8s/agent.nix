# The node's agent, in two units. Both read the cluster from the output k8s-cluster and use the
# materials chalkd grants them. chalkd restarts them when the materials change.
#
# k8s-agent does this on a control plane:
#
# - joins the node to the cluster if it is not an etcd member yet,
# - applies chalkos's add-ons and the Addon documents,
# - approves the kubelets' serving certificates,
# - renews the control plane's certificates.
#
# k8s-vip runs the VIP election, which adds the VIPs to an interface while the node holds them.
#
# Node certificates are renewed by chalkd, not by the agent. On a control plane chalkd uses the node
# issuer stored there (secrets.nix). A worker's chalkd asks the chalkd of a control plane at the
# cluster's API Endpoint, see renewVia.
{
  chalkos-k8s,
  chalkosLib,
  pkgs,
  rootSandbox,
  ...
}:
let
  run = "/run/k8s";
  pki = "${run}/pki";
  materials = [
    "ca"
    "frontProxyCA"
    "etcdCA"
    "kubeletServingCA"
    "serviceAccountKey"
    "encryptionKey"
    "kubeletClient"
  ];
  # Both units connect to etcd and the API server, read the node's addresses and routes over netlink
  # and answer the hooks on a Unix socket.
  addressFamilies = [
    "AF_UNIX"
    "AF_INET"
    "AF_INET6"
    "AF_NETLINK"
  ];
  # A unit that runs one of chalkos-k8s's loops. Its sandbox lets it write only to /run/k8s, where
  # the socket is; settings are the unit's own, which widen that.
  service = description: args: settings: {
    inherit description;
    wantedBy = [ "multi-user.target" ];
    after = [
      "chalkos-config.service"
      "k8s-prepare.service"
      "network-online.target"
    ];
    wants = [ "network-online.target" ];
    serviceConfig =
      rootSandbox
      // {
        RestrictAddressFamilies = addressFamilies;
        ReadWritePaths = [ run ];
        Type = "notify";
        ExecStart = "${pkgs.lib.getExe chalkos-k8s} ${args}";
        Restart = "on-failure";
        RestartSec = 5;
      }
      // settings;
  };
in
{
  # The agent needs no capability: root owns every file it changes, and systemd lets root restart
  # the kubelet.
  systemd.services.k8s-agent =
    service "chalkos-k8s agent: control plane, add-ons and join" "agent" {
      # The markers of the node's etcd membership.
      StateDirectory = "k8s";
      # The agent deletes etcd's data when the node leaves etcd, and the kubelet's serving
      # certificate when the kubelet is to request a new one. The - allows a directory to be
      # missing, as etcd's is on a worker. The agent can then write there only after a restart,
      # which the effect k8s-agent below does when the node gets a cluster or another type.
      ReadWritePaths = [
        run
        "-/var/lib/etcd"
        "-/var/lib/kubelet"
      ];
      # Only with this setting does a reload load the unit's credentials again. systemd does so
      # before ExecReload=, so the agent finds the new Addon documents when the signal arrives.
      RefreshOnReload = "credentials";
      ExecReload = "${pkgs.coreutils}/bin/kill -HUP $MAINPID";
    }
    // {
      # The Addon documents are withheld in the image. Only the agent gets them, as credentials.
      chalkos.kinds = [ "Addon" ];
    };
  # Adding the VIPs to an interface needs CAP_NET_ADMIN. Announcing them to the neighbours needs
  # CAP_NET_RAW, for a packet socket that sends ARP and a raw socket that sends ICMPv6.
  systemd.services.k8s-vip = service "chalkos-k8s vip: the control plane's VIP election" "vip" {
    CapabilityBoundingSet = [
      "CAP_NET_ADMIN"
      "CAP_NET_RAW"
    ];
    RestrictAddressFamilies = addressFamilies ++ [ "AF_PACKET" ];
  };

  chalkos.secrets.grantTo = {
    "k8s-agent.service" = materials;
    "k8s-vip.service" = materials;
  };

  # Both units read the cluster only when they start, so a new one restarts them. New Addon
  # documents only need a reload, which applies the control plane's objects again.
  chalkos.effects.k8s-agent = {
    outputs = [ "k8s-cluster" ];
    after = [ "k8s-node" ];
    restart = [
      "k8s-agent.service"
      "k8s-vip.service"
    ];
  };
  chalkos.effects.k8s-addons = {
    kinds = [ "Addon" ];
    reload = [ "k8s-agent.service" ];
  };

  # Both units restart 5 seconds after a failure and so never count as failed. The health check only
  # notices that one cannot start if it is listed here. k8s-vip is active on every node, also on a
  # worker and without a VIP or a cluster.
  chalkos.upgrade.healthUnits = [
    "k8s-agent.service"
    "k8s-vip.service"
  ];

  # Workers renew their node certificates through the chalkd of a control plane, at the API
  # Endpoint.
  chalkos.nodeCertificate.renewVia = {
    endpoint = chalkosLib.cel ''config["k8s.chalkos.dev/v1alpha1"].Cluster.map(n, config["k8s.chalkos.dev/v1alpha1"].Cluster[n].spec.endpoint.endpointRef.name)[0]'';
    port = "chalkd";
  };

  # The control plane's certificates. k8s-prepare.service writes them first, and the agent renews
  # them.
  chalkos.certificates = {
    apiserver = {
      file = "${pki}/apiserver.crt";
      optional = true;
    };
    apiserver-kubelet-client = {
      file = "${pki}/apiserver-kubelet-client.crt";
      optional = true;
    };
    apiserver-etcd-client = {
      file = "${pki}/apiserver-etcd-client.crt";
      optional = true;
    };
    front-proxy-client = {
      file = "${pki}/front-proxy-client.crt";
      optional = true;
    };
    etcd-server = {
      file = "${pki}/etcd/server.crt";
      optional = true;
    };
    etcd-peer = {
      file = "${pki}/etcd/peer.crt";
      optional = true;
    };
  };
}
