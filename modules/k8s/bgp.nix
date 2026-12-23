# The comments # --8<-- mark the section the docs include.

# BGP with FRR, while chalkos.k8s.bgp.enable is true. FRR comes from chalkos-router's
# nixosModules.frr. It runs the sessions of the node's BGPSpeaker with its BGPPeers. chalkos-k8s
# render frr renders its config into the output k8s-frr.
#
# FRR announces the addresses of the speaker's export interfaces: the node's own and, while the node
# holds it on one of them, the VIP. It installs the default routes its peers send. On a node without
# a BGPSpeaker, FRR does not run.
{
  chalkos-k8s,
  chalkosLib,
  config,
  k8sTypes,
  lib,
  pkgs,
  ...
}:
let
  inherit (chalkosLib) cel;
  inherit (k8sTypes) group;
  kinds = import ./bgp-kinds.nix { inherit chalkosLib group lib; };
  exe = lib.getExe chalkos-k8s;
  nft = lib.getExe pkgs.nftables;
  firewall = config.networking.firewall.enable;
  # The packet mark bit for BFD's port, set by the table of the output k8s-bfd. firewall.nix and
  # registry.nix define the other marks.
  mark = "0x08000000";
  bfdTable = "${config.chalkos.outputs.k8s-bfd.dir}/bfd.nft";
  # Whether the config c has a BGPSpeaker.
  speaker = c: "size(${cel.documents c "${group.group}/${group.version}" "BGPSpeaker"}) > 0";
in
{
  options.chalkos.k8s.bgp.enable = lib.mkOption {
    type = lib.types.bool;
    default = true;
    description = "Whether the image runs BGP: the kinds `BGPSpeaker` and `BGPPeer`, and FRR, which runs BGP and BFD on the nodes whose config holds a `BGPSpeaker`.";
  };

  config = lib.mkIf config.chalkos.k8s.bgp.enable (
    lib.mkMerge [
      {
        chalkos.kinds = kinds;
        chalkos.tests = import ./bgp-tests.nix { inherit firewall; };

        # --8<-- [start:frr]
        chalkos.router.frr = {
          enable = true;
          rendered = "${config.chalkos.outputs.k8s-frr.dir}/frr.conf";
          # The config without any documents, for a node that has no rendered one, as in maintenance
          # mode. FRR then runs no BGP.
          fallback = pkgs.runCommand "frr-fallback.conf" { } ''
            mkdir out
            echo '{"node": {"name": ""}, "documents": {}}' | OUT=$PWD/out ${exe} render frr
            cp out/frr.conf $out
          '';
          # This file exists only when the config has a BGPSpeaker.
          marker = "${config.chalkos.outputs.k8s-frr.dir}/speaker";
        };

        # The Node is an input because its IPv4 address is the default router ID.
        chalkos.outputs.k8s-frr = {
          inputs = lib.attrNames kinds ++ [ "Node" ];
          render = [
            exe
            "render"
            "frr"
          ];
          inherit (config.chalkos.router.frr) check;
        };
        # --8<-- [end:frr]
        # If frr.service has failed, the reload restarts it instead, which also applies the new
        # config.
        chalkos.effects.k8s-frr = {
          outputs = [ "k8s-frr" ] ++ lib.optional firewall "k8s-bfd";
          reload = [ "frr.service" ];
          after = [
            "networkd"
            "links"
          ];
        };
        # Adding the BGPSpeaker starts FRR and removing it stops FRR. A restart does both, because
        # the unit checks for the marker when it starts.
        chalkos.effects.k8s-bgp-speaker = {
          when = "(${speaker "config"}) != (${speaker "oldConfig"})";
          restart = [ "frr.service" ];
          start = true;
          after = [
            "networkd"
            "links"
          ];
        };
        # Gives frr.service the Secret values that the peers' password fields refer to, as
        # credentials.
        systemd.services.frr.chalkos.kinds = [ "BGPPeer" ];
      }
      (lib.mkIf firewall {
        # BFD's control packets arrive on UDP port 3784 from a source port the neighbour chooses, so
        # they belong to no connection the firewall tracks. The NixOS firewall drops whatever its
        # own input chain does not accept. The table of the output k8s-bfd therefore marks the
        # packets of BGPPeers with bfd, and the firewall accepts that mark.
        chalkos.outputs.k8s-bfd = {
          inputs = [
            "BGPPeer"
            "BGPSpeaker"
          ];
          render = [
            exe
            "render"
            "bfd"
            mark
          ];
          # nft checks a table with the kernel, which needs CAP_NET_ADMIN. The check gets it in its
          # own user and network namespace. A node without a BGPSpeaker has no table.
          check = chalkosLib.check.each "bfd.nft" [
            "${pkgs.util-linux}/bin/unshare"
            "--map-root-user"
            "--net"
            nft
            "--check"
            "--file"
            "$FILE"
          ];
        };
        # Load the table before FRR starts and, on a reload, before FRR takes new peers. Delete it
        # when FRR stops. The + runs these commands as root with every capability.
        systemd.services.frr = {
          after = [ "nftables.service" ];
          serviceConfig = {
            ExecStartPre = "+${nft} -f ${bfdTable}";
            ExecReload = lib.mkBefore [ "+${nft} -f ${bfdTable}" ];
            ExecStopPost = "-+${nft} delete table inet k8s-bfd";
          };
        };
        networking.firewall.extraInputRules = "udp dport 3784 meta mark & ${mark} == ${mark} accept";
      })
    ]
  );
}
