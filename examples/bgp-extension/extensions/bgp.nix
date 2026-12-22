# BGP sessions with bird instead of chalkos-k8s's FRR, built with chalkos's extension API. This is
# the running example of docs/extend/bgp-extension.md. An image with this module accepts two new
# kinds: Speaker, the node's own side of its sessions, and Peer, a neighbour.
#
# - The validator bgp-peers refuses interfaces that the node does not configure.
# - The output bird-conf renders bird's config. bird reloads when it changes.
# - The diagnostic bird-protocols shows bird's sessions.
#
# bird announces the addresses of the Speaker's interfaces, such as the node's address and the
# Kubernetes API's routed VIP on a dummy interface. It installs the default route its peers send. A
# Peer's password comes from a Secret and reaches bird as a credential. The rendered config contains
# only the credential's name.
#
# The guide includes the sections marked with # --8<--.
{
  chalkosLib,
  config,
  lib,
  pkgs,
  ...
}:
let
  bird = config.services.bird.package;
  # A Linux interface name of at most 15 characters, without globs, as bird.conf quotes it.
  interfaceName = lib.types.strMatching "[A-Za-z0-9_.-]{1,15}";
  # A decimal octet of an IPv4 address, without leading zeros.
  octet = "25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9]";
  # --8<-- [start:credentials]
  # bird cannot read a password from a file, so bird-credentials.rs writes each of the unit's
  # credentials as a constant of bird's config. It is a compiled program because the unit has no
  # shell.
  credentials = pkgs.writers.writeRustBin "bird-credentials" { } (
    builtins.readFile ./bird-credentials.rs
  );
  # --8<-- [end:credentials]
in
{
  # --8<-- [start:kind]
  chalkos.kinds.Peer = {
    group = "bgp.example.org";
    version = "v1alpha1";
    description = "A BGP neighbour that the node's bird runs a session with on each of the given interfaces.";
    multiple = true;
    spec = {
      # The address ends up in bird.conf. The type accepts only IPv4 and IPv6 addresses, so it
      # cannot contain anything that ends bird's statement. The rule limits it to IPv6, because
      # bird.conf only sets up IPv6 sessions.
      address = chalkosLib.mkOption {
        type = chalkosLib.types.address;
        example = "fdc8:a1b2:c3d4:1::1";
        description = "IPv6 address of the neighbour, on the subnet of the interfaces the sessions run on.";
        rules = [
          {
            description = "A neighbour has an IPv6 address.";
            rule = ''ip(self).family() == "ipv6"'';
            messageExpression = ''self + " is no IPv6 address; bird runs IPv6 sessions alone"'';
          }
        ];
      };
      # The AS number identifies the neighbour, so it cannot change. A new number needs a new Peer.
      asn = chalkosLib.mkOption {
        type = lib.types.ints.between 1 4294967295;
        example = 65000;
        description = "AS number of the neighbour.";
        rules = [
          {
            description = "A Peer keeps its AS number.";
            rule = "self == oldSelf";
            messageExpression = ''"the AS number stays " + string(oldSelf) + "; add a Peer of another name for " + string(self)'';
          }
        ];
      };
      # The names end up in bird.conf in quotes. Globs are not allowed, so a Peer lists each port by
      # its exact name.
      interfaces = chalkosLib.mkOption {
        type = lib.types.nonEmptyListOf interfaceName;
        example = [
          "fabric-a"
          "fabric-b"
        ];
        unique = {
          across = "list";
          hint = "list each interface once";
        };
        description = "Interfaces on which bird runs a session with the neighbour, one each, bound to the interface.";
      };
      password = lib.mkOption {
        type = lib.types.nullOr chalkosLib.types.secretRef;
        default = null;
        example = {
          secretRef = {
            name = "bgp";
            key = "password";
          };
        };
        description = "Key of a Secret that holds the sessions' TCP MD5 password; null for none.";
      };
      bfd = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = "Whether BFD watches each session, so that bird ends it within about a second of its link failing.";
      };
    };
  };
  # --8<-- [end:kind]

  # --8<-- [start:speaker]
  # By default bird uses an IPv4 address of the node as its router ID. An IPv6-only node has none,
  # so the Speaker sets the router ID.
  chalkos.kinds.Speaker = {
    group = "bgp.example.org";
    version = "v1alpha1";
    description = "The node's side of its BGP sessions: its AS number, its router ID and the interfaces whose addresses bird announces.";
    spec = {
      asn = lib.mkOption {
        type = lib.types.ints.between 1 4294967295;
        example = 65001;
        description = "AS number of the node.";
      };
      routerID = chalkosLib.mkOption {
        type = lib.types.strMatching "(${octet})([.](${octet})){3}";
        example = "0.0.0.11";
        description = "Router ID of the node in the form of an IPv4 address, unique within the node's AS.";
        rules = [
          {
            description = "A router ID is not 0.0.0.0.";
            rule = ''self != "0.0.0.0"'';
            message = "bird takes no router ID 0.0.0.0; give the node another one, unique within its AS";
          }
        ];
      };
      export.interfaces = lib.mkOption {
        type = lib.types.nonEmptyListOf interfaceName;
        example = [ "node0" ];
        description = "Interfaces whose addresses bird announces to every Peer, such as a dummy interface that holds the node's address.";
      };
    };
  };
  # --8<-- [end:speaker]

  # --8<-- [start:grant]
  # Gives bird the Secret values that the Peers' password fields refer to, as credentials.
  systemd.services.bird.chalkos.kinds = [ "Peer" ];
  # --8<-- [end:grant]

  # --8<-- [start:output]
  # bird.conf has one session per Peer and interface. The check parses it with bird -p, without
  # running it. The constants of the password lines exist only on the node, so bird-conf-check.jq
  # defines them before it includes bird.conf. The check uses execline to pipe that config into
  # bird, because chalkd runs it without a shell and without a usable PATH.
  chalkos.outputs.bird-conf = {
    inputs = [
      "Speaker"
      "Peer"
    ];
    render = chalkosLib.render.template ./bird.conf.tmpl;
    check = pkgs.writeScript "bird-conf-check" ''
      #!${pkgs.execline}/bin/execlineb -P
      importas -i out OUT
      pipeline { ${lib.getExe pkgs.jq} -Rrs --arg conf ''${out}/bird.conf -f ${./bird-conf-check.jq} ''${out}/bird.conf }
      ${bird}/bin/bird -p -c /dev/stdin
    '';
  };
  # --8<-- [end:output]

  # --8<-- [start:validator]
  # bird binds each session to an interface and announces the addresses of the Speaker's interfaces.
  # A schema cannot check that the node configures these interfaces, so the validator looks for
  # their names in the node's Network documents. It also refuses Peers without a Speaker.
  chalkos.validators.bgp-peers = {
    inputs = [
      "Peer"
      "Speaker"
      "Network"
    ];
    program = chalkosLib.validate.jq ./bgp-peers.jq;
  };
  # --8<-- [end:validator]
  chalkos.tests =
    let
      # A test of bgp-peers with the config tests/<name>.yaml and the refusals it must get.
      validatorTest = name: refusals: {
        "bgp-${name}" = {
          config = ./tests + "/${name}.yaml";
          inherit refusals;
        };
      };
      # The ends of the messages for an interface without a Network document, for a Peer and for the
      # Speaker.
      configured = "an interface the node configures";
      unconfigured = "has no Network document; bird binds the session to ${configured}";
      unexported = "has no Network document; bird announces the addresses of ${configured}";
    in
    {
      # --8<-- [start:tests]
      # The image accepts the example: bgp-peers refuses nothing, bird can parse the rendered
      # bird.conf, and the file equals the golden file.
      bgp-fabric = {
        config = ./bgp-examples/fabric.yaml;
        outputs.bird-conf = ./tests/fabric/bird-conf;
      };
      # A new password does not change bird.conf, which contains only the credential's name. bird
      # still reloads, to read the new credential.
      bgp-new-password = {
        before = ./bgp-examples/fabric.yaml;
        config = ./tests/fabric-new-password.yaml;
        outputs.bird-conf = ./tests/fabric/bird-conf;
        effects = [ "bird" ];
      };
      # --8<-- [end:tests]
      # The rule of the field asn refuses a new AS number, with the refusal shown in
      # docs/extend/bgp-extension.md.
      bgp-new-asn = {
        before = ./bgp-examples/fabric.yaml;
        config = ./tests/new-asn.yaml;
        refusals = [
          {
            kind = "Peer";
            name = "router";
            path = "spec.asn";
            message = "the AS number stays 65000; add a Peer of another name for 65002";
          }
        ];
      };
    }
    # The refusal docs/extend/bgp-extension.md shows.
    // validatorTest "unconfigured-peer-interface" [
      {
        kind = "Peer";
        name = "router";
        path = "spec.interfaces[2]";
        message = "fabric-c ${unconfigured}";
      }
    ]
    // validatorTest "configured-interfaces" [ ]
    // validatorTest "match-lists" [ ]
    // validatorTest "match-spaced-names" [ ]
    // validatorTest "match-glob" [
      {
        kind = "Peer";
        name = "router";
        path = "spec.interfaces[0]";
        message = "fabric-a ${unconfigured}";
      }
    ]
    // validatorTest "unconfigured-export" [
      {
        kind = "Speaker";
        name = "bgp";
        path = "spec.export.interfaces[0]";
        message = "node0 ${unexported}";
      }
    ]
    // validatorTest "peer-without-speaker" [
      {
        kind = "Peer";
        name = "router";
        path = "metadata.name";
        message =
          "a node with Peer documents needs a Speaker document, "
          + "which gives bird its AS number and router ID";
      }
    ]
    // validatorTest "no-peers" [ ];

  # --8<-- [start:service]
  services.bird = {
    enable = true;
    # The node's constants, then the rendered config. Neither file exists when the image is built,
    # so the module cannot check its config then. bird-conf's check does that instead.
    config = ''
      include "/run/bird/credentials.conf";
      include "${config.chalkos.outputs.bird-conf.dir}/bird.conf";
    '';
    checkConfig = false;
  };
  # Use chalkos's service sandbox instead of the one nixpkgs gives bird. It is widened by the
  # capabilities nixpkgs grants bird, and by the address families of the sessions and the kernel's
  # routes. bird and bird-credentials can only write to /run/bird, the unit's runtime directory.
  systemd.services.bird.serviceConfig =
    lib.mapAttrs (_: lib.mkForce) (
      chalkosLib.sandbox.hardened
      // {
        CapabilityBoundingSet = [
          "CAP_NET_ADMIN"
          "CAP_NET_BIND_SERVICE"
          "CAP_NET_RAW"
        ];
        RestrictAddressFamilies = [
          "AF_UNIX"
          "AF_NETLINK"
          "AF_INET"
          "AF_INET6"
        ];
      }
    )
    // {
      ExecStartPre = lib.getExe credentials;
      # A reload reads the credentials again and rewrites the constants, so a rotated password
      # reaches bird without a restart.
      RefreshOnReload = "credentials";
      ExecReload = lib.mkForce [
        (lib.getExe credentials)
        "${bird}/bin/birdc configure"
      ];
    };
  # --8<-- [end:service]

  # --8<-- [start:network]
  # By default networkd removes routes it did not configure itself whenever it configures a link.
  # That would remove the default route bird installs, so it is switched off here, as on router
  # images.
  #
  # The firewall has to accept BFD's control packets explicitly. They arrive on UDP port 3784 from a
  # source port the neighbour chooses, so they belong to no connection the firewall tracks.
  systemd.network.config.networkConfig = {
    ManageForeignRoutes = false;
    ManageForeignNextHops = false;
  };
  networking.firewall.allowedUDPPorts = [ 3784 ];
  # --8<-- [end:network]

  # --8<-- [start:effect]
  # birdc configure makes bird read its config again and keeps the sessions. A restart would drop
  # them.
  chalkos.effects.bird = chalkosLib.reloadOn { outputs = [ "bird-conf" ]; } [ "bird.service" ];
  # --8<-- [end:effect]

  # --8<-- [start:diagnostic]
  # chalkctl node diag <node> bird-protocols shows bird's sessions. birdc -r queries bird read-only
  # over its socket, which is writable for bird's group. A session is named after its Peer and
  # interface, such as router_fabric-a. The name is quoted because of the hyphen.
  chalkos.diagnostics.bird-protocols = {
    description = "The protocols bird runs and the state of their BGP sessions.";
    command = [
      "${bird}/bin/birdc"
      "-r"
      "show"
      "protocols"
      "'{protocol}'"
    ];
    parameters.protocol = {
      type = "pattern";
      regex = "^[A-Za-z0-9][A-Za-z0-9._-]*$";
      optional = true;
      description = "Name of a protocol, such as router_fabric-a for the session of the Peer router on fabric-a, which alone is shown; every protocol when left out.";
    };
    role = "reader";
    timeout = "10s";
    groups = [ "bird" ];
  };
  # --8<-- [end:diagnostic]
}
