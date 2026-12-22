# Tests of the BGP kinds and outputs: the rendered frr.conf and BFD firewall table, the refusals of
# the kinds' rules, and the effects of a delivery. A new password must reload FRR; adding or
# removing the speaker must restart it.
#
# firewall says whether the image has the output k8s-bfd. Configs in tests/bgp that contain a Node
# also get the cluster of tests/bgp/cluster.yaml, because the output k8s-cluster needs both.
{ firewall }:
let
  # The config of tests/bgp/<name>.yaml.
  config =
    name:
    let
      file = ./tests/bgp + "/${name}.yaml";
      text = builtins.readFile file;
    in
    if builtins.replaceStrings [ "kind: Node\n" ] [ "" ] text != text then
      builtins.toFile "k8s-bgp-${name}.yaml" (builtins.readFile ./tests/bgp/cluster.yaml + "---\n" + text)
    else
      file;
  # A test that tests/bgp/<name>.yaml gets the given refusals.
  refused = name: refusals: {
    "k8s-bgp-${name}" = {
      config = config name;
      node = "r1";
      inherit refusals;
    };
  };
  unconfigured = i: what: "${i} has no Network document whose [Match] Name= names it; ${what}";
  sessions = "FRR runs sessions on interfaces the node configures";
  # A test that tests/bgp/<name>.yaml renders the golden directory tests/bgp/<name>/k8s-frr. With
  # the firewall it also compares k8s-bfd, if that golden directory exists.
  rendered = name: {
    "k8s-bgp-${name}" = {
      config = config name;
      node = "r1";
      outputs = {
        k8s-frr = ./tests/bgp + "/${name}/k8s-frr";
      }
      // (
        let
          bfd = ./tests/bgp + "/${name}/k8s-bfd";
        in
        if firewall && builtins.pathExists bfd then { k8s-bfd = bfd; } else { }
      );
    };
  };
in
# Each of these renders a frr.conf that must also pass vtysh's check.
rendered "unnumbered"
// rendered "address-interface"
// rendered "address"
// rendered "mixed"
// rendered "none"
// {
  # A new password does not change frr.conf, which contains only the credential's name. FRR still
  # reloads, to read the new credential.
  k8s-bgp-new-password = {
    node = "r1";
    before = config "address-interface";
    config = config "address-interface-new-password";
    outputs.k8s-frr = ./tests/bgp/address-interface/k8s-frr;
    effects = [ "k8s-frr" ];
  };
  # Adding the first speaker restarts frr.service, which then finds the marker and starts FRR.
  # Without a speaker there is no marker, and the restart stops FRR.
  k8s-bgp-add-speaker = {
    node = "r1";
    before = config "unnumbered-without-speaker";
    config = config "unnumbered";
    outputs.k8s-frr = ./tests/bgp/unnumbered/k8s-frr;
    effects = [
      "k8s-bgp-speaker"
      "k8s-frr"
    ];
  };
  k8s-bgp-remove-speaker = {
    node = "r1";
    before = config "unnumbered";
    config = config "unnumbered-without-speaker";
    outputs.k8s-frr = ./tests/bgp/none/k8s-frr;
    effects = [
      "k8s-bgp-speaker"
      "k8s-frr"
    ];
  };
  # The AS number of a speaker cannot change.
  k8s-bgp-new-asn = {
    node = "r1";
    before = config "unnumbered";
    config = config "new-asn";
    refusals = [
      {
        kind = "BGPSpeaker";
        name = "bgp";
        path = "spec.asn";
        message = "the AS number stays 65001; to change it, deliver the config without the BGPSpeaker, which ends the node's sessions, and then with the new AS number";
      }
    ];
  };
  # The AS number of a peer cannot change.
  k8s-bgp-new-peer-asn = {
    node = "r1";
    before = config "unnumbered";
    config = config "new-peer-asn";
    refusals = [
      {
        kind = "BGPPeer";
        name = "fabric";
        path = "spec.asn";
        message = "the AS number stays 65000; add a BGPPeer of another name for 65003";
      }
    ];
  };
}
// refused "bad-fields" [
  {
    kind = "BGPPeer";
    name = "empty";
    path = "spec";
    message = "the peer names neither address nor interfaces; give its address, the interfaces of unnumbered sessions, or the address and the one interface its session runs on";
  }
  {
    kind = "BGPPeer";
    name = "link-local";
    path = "spec.address";
    message = "the address fe80::1 is no neighbour's: give a unicast address, neither loopback nor link-local; a neighbour on a link without one takes interfaces alone";
  }
  {
    kind = "BGPPeer";
    name = "dotted";
    path = "spec.interfaces";
    message = "the interface 10.0.0.1 is named like an address, which FRR cannot tell from a neighbour's; rename the interface";
  }
  {
    kind = "BGPPeer";
    name = "password";
    path = "spec.password";
    message = "the Secret's name and key hold letters, digits, '.', '_' and '-' alone, as the names of frr.service's credentials do";
  }
  {
    kind = "BGPSpeaker";
    name = "bgp";
    path = "spec.routerID";
    message = "FRR takes no router ID 0.0.0.0; give the node another one, unique within its AS";
  }
]
// refused "duplicate-address" [
  {
    message = ''BGPPeer/router-enp1s0, BGPPeer/router-enp2s0: spec.address "fdc8:a1b2:c3d4:1::1" is not unique; FRR runs one session per neighbour address; give the neighbour one BGPPeer per address, a different address on each link'';
  }
]
// refused "shared-unnumbered" (
  map
    (name: {
      kind = "BGPPeer";
      inherit name;
      path = "spec";
      message = "fabric1 carries the unnumbered sessions of another BGPPeer too; FRR runs one unnumbered session per interface, so give the neighbour on that link one BGPPeer";
    })
    [
      "fabric"
      "spine"
    ]
)
// refused "no-router-id" [
  {
    kind = "BGPSpeaker";
    name = "bgp";
    path = "spec";
    message = "the Node's nodeIP.addresses hold no IPv4 address, which FRR would take as its router ID; give routerID, an IPv4 address unique within the node's AS, such as 0.0.0.11";
  }
]
// refused "unconfigured-peer-interface" [
  {
    kind = "BGPPeer";
    name = "fabric";
    path = "spec.interfaces";
    message = unconfigured "fabric2" sessions;
  }
]
// refused "unconfigured-export" [
  {
    kind = "BGPSpeaker";
    name = "bgp";
    path = "spec.export.interfaces";
    message = unconfigured "node0" "FRR announces the addresses of interfaces the node configures";
  }
]
// refused "match-glob" [
  {
    kind = "BGPPeer";
    name = "fabric";
    path = "spec.interfaces";
    message = unconfigured "fabric0" sessions;
  }
]
// refused "peer-without-speaker" [
  {
    kind = "BGPPeer";
    name = "fabric";
    path = "spec";
    message = "a node with BGPPeer documents needs a BGPSpeaker document, which gives FRR its AS number and router ID";
  }
]
// refused "address-two-interfaces" [
  {
    kind = "BGPPeer";
    name = "router";
    path = "spec";
    message = "FRR binds a session to an address to one interface, so a peer with an address names one interface at most; for a neighbour on several links, give each link a BGPPeer of its own with the neighbour's address on that link, a different address on each, or leave the address out for unnumbered sessions";
  }
]
