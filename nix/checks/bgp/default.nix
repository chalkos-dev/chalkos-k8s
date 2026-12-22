# The VM check bgp. It runs the config that chalkos-k8s render frr renders in the situation networkd
# leaves on a node after SLAAC: the address is noprefixroute, and the subnet route has the protocol
# ra. zebra therefore sees a kernel route and not a connected one, which is why the config has
# disable-connected-check. The check proves that the node:
#
# - establishes a numbered BGP session,
# - installs the peer's default route with the node's address as its source,
# - announces the node's address,
# - sends no router advertisements,
# - withdraws the route when the link goes down.
#
# One VM of 1 GiB runs the node's FRR in the host's network namespace and the router's FRR in
# another one.
{
  pkgs,
  lib,
  nixos,
  chalkos-k8s,
}:
let
  frr = nixos.config.chalkos.router.frr.package;
  doc = kind: name: spec: {
    apiVersion = "k8s.chalkos.dev/v1alpha1";
    inherit kind spec;
    metadata.name = name;
  };
  # The documents in the form chalkd passes to the renderer. BFD and authentication do not affect
  # how the neighbour's route is resolved, so they are left out.
  input = pkgs.writeText "bgp-input.json" (
    builtins.toJSON {
      node.name = "node";
      documents = {
        Node = [ (doc "Node" "default" { nodeIP.addresses = [ "fdc8:a1b2:c3d4:ff::11" ]; }) ];
        BGPSpeaker = [
          (doc "BGPSpeaker" "bgp" {
            asn = 65001;
            routerID = "0.0.0.11";
            export.interfaces = [ "node0" ];
          })
        ];
        BGPPeer = [
          (doc "BGPPeer" "router" {
            asn = 65000;
            address = "fdc8:a1b2:c3d4:1::2";
            interfaces = [ "enp3s0" ];
            password = null;
            bfd = false;
            import = "default";
          })
        ];
      };
    }
  );
  rendered = pkgs.runCommand "bgp-check-config" { } ''
    mkdir $out
    OUT=$out ${lib.getExe chalkos-k8s} render frr <${input}
  '';
  routerConfig = pkgs.writeText "bgp-check-router.conf" ''
    frr defaults traditional
    hostname router
    log stdout informational
    router bgp 65000
     bgp router-id 0.0.0.1
     no bgp default ipv4-unicast
     no bgp ebgp-requires-policy
     neighbor fdc8:a1b2:c3d4:1::11 remote-as 65001
     neighbor fdc8:a1b2:c3d4:1::11 passive
     neighbor fdc8:a1b2:c3d4:1::11 timers connect 1
     address-family ipv6 unicast
      neighbor fdc8:a1b2:c3d4:1::11 activate
      neighbor fdc8:a1b2:c3d4:1::11 default-originate
     exit-address-family
    exit
    end
  '';
  script = pkgs.writeShellApplication {
    name = "bgp-check";
    runtimeInputs = [
      pkgs.iproute2
      pkgs.jq
      pkgs.iputils
      pkgs.gnugrep
      pkgs.coreutils
      pkgs.procps
      frr
    ];
    text = ''
      node_vtysh() { vtysh --config_dir /run/node --vty_socket /run/node "$@"; }
      on_router() { ip netns exec router "$@"; }
      debug() {
        ip -6 address >&2
        ip -6 route >&2
        on_router ip -6 route >&2
        cat /run/node/*.log /run/router/*.log >&2 || true
        node_vtysh -c 'show bgp neighbors' >&2 || true
      }
      fail() {
        debug
        echo "bgp-check: $1" >&2
        exit 1
      }
      # retry N MESSAGE COMMAND runs the command up to N times, 0.1 seconds apart, and then fails
      # with the message.
      retry() {
        local n=$1 message=$2
        shift 2
        for _ in $(seq "$n"); do
          if "$@"; then return 0; fi
          sleep 0.1
        done
        fail "$message"
      }

      # zebra installs a default route from BGP only while there is no other, so remove the one the
      # VM got from QEMU's router advertisements.
      sysctl -qw net.ipv6.conf.all.accept_ra=0 net.ipv6.conf.eth0.accept_ra=0
      ip -6 route flush default
      mkdir -p /run/node /run/router
      echo "service integrated-vtysh-config" >/run/node/vtysh.conf
      ip netns add router
      ip -n router link set lo up
      ip link add enp3s0 type veth peer name eth0 netns router
      ip -n router address add fdc8:a1b2:c3d4:1::2/64 dev eth0 nodad
      ip -n router link set eth0 up
      ip link set enp3s0 up
      ip -6 address add fdc8:a1b2:c3d4:1::11/64 dev enp3s0 noprefixroute nodad
      ip -6 route add fdc8:a1b2:c3d4:1::/64 dev enp3s0 proto ra metric 1024
      ip link add node0 type dummy
      ip link set node0 up
      ip -6 address add fdc8:a1b2:c3d4:ff::11/128 dev node0
      retry 50 "the kernel could not reach the router over the RA route" ping -6 -c 1 -W 1 fdc8:a1b2:c3d4:1::2

      # Each namespace has its own zebra and bgpd with separate sockets and logs.
      daemons=${frr}/libexec/frr
      # As on a node, mgmtd reads zebra's part of the config, such as the source address of BGP's
      # routes, and passes it to zebra. Its sockets are in the path space node, so that the router's
      # zebra does not take this config.
      cp ${rendered}/frr.conf /run/node/frr.conf
      mkdir -p /run/frr/node /var/lib/frr/node
      "$daemons/mgmtd" -N node -u root -g root -i /run/node/mgmtd.pid \
        --vty_socket /run/node --log stdout >/run/node/mgmtd.log 2>&1 &
      retry 100 "the node's mgmtd did not start" test -S /run/node/mgmtd.vty
      node_vtysh -b -d mgmtd
      "$daemons/zebra" -N node -u root -g root -f /dev/null -i /run/node/zebra.pid -z /run/node/zserv.api \
        --vty_socket /run/node --log stdout >/run/node/zebra.log 2>&1 &
      on_router "$daemons/zebra" -u root -g root -f /dev/null -i /run/router/zebra.pid -z /run/router/zserv.api \
        --vty_socket /run/router --log stdout >/run/router/zebra.log 2>&1 &
      retry 100 "the node's zebra did not start" test -S /run/node/zserv.api
      retry 100 "the router's zebra did not start" test -S /run/router/zserv.api
      start_node() {
        "$daemons/bgpd" -N node -u root -g root -f /run/node/frr.conf -i /run/node/bgpd.pid -z /run/node/zserv.api \
          --vty_socket /run/node --log stdout >>/run/node/bgpd.log 2>&1 &
      }
      on_router "$daemons/bgpd" -u root -g root -f ${routerConfig} -i /run/router/bgpd.pid -z /run/router/zserv.api \
        --vty_socket /run/router --log stdout >/run/router/bgpd.log 2>&1 &

      start_node
      established() { node_vtysh -c 'show bgp neighbors fdc8:a1b2:c3d4:1::2' | grep -q 'BGP state = Established'; }
      default_route() { ip -j -6 route show default | jq -e 'any(.[]; .protocol == "bgp")' >/dev/null; }
      announced() { on_router ip -j -6 route show fdc8:a1b2:c3d4:ff::11/128 | jq -e 'any(.[]; .protocol == "bgp")' >/dev/null; }
      retry 300 "the rendered config did not establish BGP over the RA route" established
      retry 100 "BGP did not install the default route" default_route
      # The route must have the node's address as its source, so that the node reaches the others
      # from it.
      ip -j -6 route show default proto bgp | jq -e 'any(.[]; .prefsrc == "fdc8:a1b2:c3d4:ff::11")' >/dev/null ||
        fail "BGP's default route does not take the node's address as its source"
      retry 100 "the router did not learn the node's address" announced
      # The node must not send router advertisements on enp3s0. The session does not need them, and
      # they would advertise the link's prefix as on-link, against the router's.
      ras=$(node_vtysh -c 'show ipv6 nd ra-interfaces')
      if grep -qw enp3s0 <<<"$ras"; then
        fail "the node sends router advertisements on enp3s0"
      fi

      ip link set enp3s0 down
      withdrawn() { ! default_route; }
      retry 100 "the default route stayed after the link went down" withdrawn
    '';
  };
in
pkgs.testers.runNixOSTest {
  name = "chalkos-k8s-bgp";
  nodes.machine = {
    virtualisation.memorySize = 1024;
    # FRR's daemons run as root here and need the group of the VTY sockets.
    users.groups.frrvty.members = [ "root" ];
    networking.firewall.enable = false;
  };
  testScript = ''
    machine.wait_for_unit("multi-user.target")
    machine.succeed("${lib.getExe script} >&2")
  '';
}
