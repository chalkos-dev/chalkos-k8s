# The comments # --8<-- mark the section the docs include.

# The firewall of Kubernetes images. It opens the ports of the kubelet and the NodePorts, and on
# control planes also the control plane's ports. flannel's VXLAN is accepted only when sent to the
# node's addresses.
{
  chalkos-k8s,
  chalkosLib,
  config,
  lib,
  pkgs,
  rootSandbox,
  ...
}:
let
  flannel = config.chalkos.k8s.cni.provider == "flannel";
  exe = lib.getExe chalkos-k8s;

  # flannel's VXLAN carries pod traffic unauthenticated, so accept it only when sent to the node's
  # addresses, which flanneld uses. The packet must also arrive on the interface with that address,
  # unless the address is on a loopback or dummy interface.
  #
  # chalkos-k8s prepare picks the addresses only after the firewall has started. It therefore fills
  # a table of its own (pkg/kubernetes/vxlan) that marks these packets, and the firewall accepts the
  # mark. Reloads of the firewall do not touch that table.
  vxlanFirewall = flannel && config.networking.firewall.enable;
  # The packet mark bit set by chalkos-k8s's table. It must equal vxlan.Mark; the vxlan-rule check
  # fails if it does not.
  vxlanMark = "0x01000000";

  # The packet mark bit for the control plane's ports, set by k8s-controlplane. kube-proxy (0x4000,
  # 0x8000), flannel and the VXLAN rule use other bits. It is cleared on every packet the node
  # receives, so the cluster's own network plugin (cni.provider "none") must not use it.
  controlPlaneMark = "0x02000000";
in
{
  config = {
    systemd.services.k8s-prepare = lib.mkIf vxlanFirewall {
      after = [ "nftables.service" ];
      path = [ pkgs.nftables ];
      serviceConfig = {
        # nft loads the table over netlink, which needs CAP_NET_ADMIN. mkForce, because the module
        # system would join the list with node.nix's, whose empty entry clears the set.
        CapabilityBoundingSet = lib.mkForce [ "CAP_NET_ADMIN" ];
        # Accept no VXLAN until the addresses are picked, or if none are found.
        ExecStartPre = [ "${exe} vxlan-rule" ];
        # prepare fills the table as its last step. The node therefore counts as prepared only with
        # the rules in place, and a failure to load them fails the unit.
        ExecStart = lib.mkForce "${exe} prepare --vxlan-rule";
      };
    };

    # Creates etcd's directory on a control plane; the Node document gives the node's type. It also
    # opens the control plane's ports. The NixOS firewall drops whatever its own input chain does
    # not accept, so the unit loads a separate table, k8s-controlplane, that marks TCP to 6443, 2379
    # and 2380. The firewall accepts the mark. On a worker the table is deleted. Reloads of the
    # firewall do not touch it.
    systemd.services.k8s-controlplane = {
      description = "Open the control plane's ports and make etcd's directory by the node's type";
      chalkos.kinds = [ "Node" ];
      wantedBy = [ "multi-user.target" ];
      after = [
        "chalkos-config.service"
        "local-fs.target"
      ]
      ++ lib.optional config.networking.firewall.enable "nftables.service";
      unitConfig.RequiresMountsFor = "/var/lib/etcd";
      before = [
        "k8s-prepare.service"
        "kubelet.service"
      ];
      path = lib.optional config.networking.firewall.enable pkgs.nftables;
      # The unit can write to all of /var/lib, because it creates /var/lib/etcd there. It does not
      # use StateDirectory for that, which would create the directory on a worker too. With the
      # firewall, nft loads or deletes the table over netlink, which needs CAP_NET_ADMIN.
      serviceConfig =
        rootSandbox
        // {
          ReadWritePaths = [ "/var/lib" ];
          Type = "oneshot";
          RemainAfterExit = true;
          ExecStart =
            "${exe} controlplane"
            + lib.optionalString config.networking.firewall.enable " --firewall-mark ${controlPlaneMark}";
        }
        // lib.optionalAttrs config.networking.firewall.enable {
          CapabilityBoundingSet = [ "CAP_NET_ADMIN" ];
          RestrictAddressFamilies = [
            "AF_UNIX"
            "AF_NETLINK"
          ];
        };
    };

    # --8<-- [start:accept]
    networking.firewall = {
      allowedTCPPorts = [ 10250 ];
      allowedTCPPortRanges = [
        {
          from = 30000;
          to = 32767;
        }
      ];
      # Accept what k8s-controlplane and k8s-vxlan marked. Their tables clear the marks after this
      # chain, from these packets and from those they carry. etcd's clients and peers on the other
      # control-plane nodes need 2379 and 2380, where etcd accepts only certificates of its CA.
      # Known limitation: the ports are open to every source, not only to the cluster's node
      # addresses.
      extraInputRules = lib.concatStringsSep "\n" (
        [
          "tcp dport { 6443, 2379, 2380 } meta mark & ${controlPlaneMark} == ${controlPlaneMark} accept"
        ]
        ++ lib.optional flannel "udp dport 8472 meta mark & ${vxlanMark} == ${vxlanMark} accept"
      );
    };
    # --8<-- [end:accept]

    # k8s-controlplane reads the Node document only when it starts. The document references no
    # Secret, so comparing the specs is enough.
    chalkos.effects.controlplane-ports = {
      when = chalkosLib.cel.specsChanged "k8s.chalkos.dev/v1alpha1" "Node";
      restart = [ "k8s-controlplane.service" ];
    };
  };
}
