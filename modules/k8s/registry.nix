# The cluster registry, while chalkos.k8s.registry.enable is true. The kind ClusterRegistry, one per
# cluster, lists the addresses of the nodes that serve it. On those nodes the output k8s-registry
# contains the port, and k8s-registry.service runs chalkos-k8s-registry behind a firewall table that
# opens the port. An image has to be pushed to every endpoint, because the endpoints do not copy
# images between each other.
#
# Access:
#
# - The port allows reads with a certificate of the cluster CA, from a node or a client file, or of
#   one of the readerCAs, which are other clusters' CAs. Only an admin's client file may write.
# - The Unix socket asks for no certificate, but only the unit's group may connect. The diagnostic
#   k8s-registry uses it, and so do the hooks registry-catalog, registry-delete and registry-gc.
#
# chalkd grants the unit the node's certificate and key. The unit reads the node's trust from
# /run/chalkos/node at each request.
#
# The operations registry-list, registry-delete and registry-gc run the hooks on every node.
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
  inherit (lib) mkOption types;
  inherit (chalkosLib) cel on;
  inherit (chalkosLib.sandbox) hardened;
  inherit (chalkosLib.types) address;
  inherit (k8sTypes) group;
  cfg = config.chalkos.k8s.registry;
  # The Node documents of the delivered config, by name.
  nodes = cel.documents "config" "${group.group}/${group.version}" "Node";

  chalkos-k8s-registry = pkgs.callPackage ../../nix/packages/chalkos-k8s-registry.nix { };
  chalkos-k8s-hooks = pkgs.callPackage ../../nix/packages/chalkos-k8s-hooks.nix { };
  inherit (config.chalkos) hooks;
  # A hook that runs chalkos-k8s-hooks in the registry's group, which gives it access to the socket.
  # registry.env in the output's directory tells the hook whether the node serves the registry. The
  # sandbox hides /run/chalkos, so the directory is bound back in. It may be missing, as in
  # maintenance mode.
  registryHook =
    role:
    chalkosLib.hook {
      program = [ (lib.getExe chalkos-k8s-hooks) ];
      inherit role;
      sandbox = hardened // {
        SupplementaryGroups = [ "k8s-registry" ];
        BindReadOnlyPaths = [ "-${dir}" ];
      };
    };
  # The hooks run on every node. A node that serves no registry says so.
  everyNode = on.each (cel "true");
  registry = lib.getExe chalkos-k8s-registry;
  nft = lib.getExe pkgs.nftables;
  dir = config.chalkos.outputs.k8s-registry.dir;
  firewall = config.networking.firewall.enable;
  # The packet mark bit for the cluster registry's port, set by the unit's table. firewall.nix uses
  # 0x02000000 for the control plane and 0x01000000 for VXLAN; kube-proxy and flannel use other
  # bits. It is cleared on every packet the node receives, so the cluster's own network plugin
  # (cni.provider "none") must not use it.
  mark = "0x04000000";
  storage = "/var/lib/k8s-registry";
  # The socket that needs no certificate. Only the registry's group can use it.
  socket = "/run/k8s-registry/registry.sock";
  # The specs of the Volume documents in c that are mounted at the storage or above it, sorted by
  # name.
  storageMounts =
    c:
    ''${
      cel.specs c "storage.chalkos.dev/v1alpha1" "Volume"
    }.filter(s, s.mountPoint != null && (s.mountPoint == "${storage}" || "${storage}".startsWith(s.mountPoint + "/")))'';
in
{
  options.chalkos.k8s.registry.enable = mkOption {
    type = types.bool;
    default = true;
    description = "Whether the image carries the cluster registry: the kind `ClusterRegistry` and `chalkos-k8s-registry`, which the nodes its endpoints name serve and every node's containerd pulls the mirrored hosts' images from first.";
  };

  config = lib.mkIf cfg.enable {
    chalkos.tests = import ./registry-tests.nix { inherit pkgs; };

    chalkos.kinds.ClusterRegistry = group // {
      description = "The cluster registry: chalkos-k8s-registry on the nodes whose static addresses its endpoints name, every control plane among them. containerd on every node pulls the images of the mirrored hosts from it first, before their Mirror endpoints and the hosts themselves.";
      spec = {
        mirrors = chalkosLib.mkOption {
          # A host becomes the first component of a repository path in the cluster registry, so it
          # must be valid there. It cannot have a port, be an IPv6 address or contain two separators
          # in a row. Upper case is allowed, because it is converted to lower case.
          type = types.nonEmptyListOf (types.strMatching "[A-Za-z0-9]+(([._]|__|-+)[A-Za-z0-9]+)*");
          unique = {
            across = "list";
            as = "host";
            hint = "name each host once";
          };
          example = [
            "docker.io"
            "ghcr.io"
            "registry.k8s.io"
          ];
          description = "Registry hosts whose images containerd pulls from the cluster registry first, as image references name them, without a port; docker.io is Docker Hub. The cluster registry holds an image below its host's name, in lower case: docker.io/library/nginx is <endpoint>/docker.io/library/nginx.";
        };
        endpoints = chalkosLib.mkOption {
          type = types.nonEmptyListOf address;
          unique = {
            across = "list";
            as = "ip";
            hint = "name each address once";
          };
          example = [
            "fdc8:a1b2:c3d4:ff::11"
            "fdc8:a1b2:c3d4:ff::12"
          ];
          description = "IP addresses of the nodes that serve the cluster registry, in the order nodes pull from them; a node that serves it pulls from itself first. A node serves it when one of these is one of its static addresses, the Address= values of its Network documents, and every control plane serves it. An image pushed to the cluster registry goes to each, and nothing copies images between them.";
          # node.addresses are the node's static addresses, the same as in its node certificate.
          # ip() makes different spellings of an address equal.
          rules = [
            {
              description = "Every control plane serves the cluster registry: one of its static addresses is an endpoint.";
              rule = ''cel.bind(nodes, ${nodes}, !nodes.exists(n, nodes[n].spec.type == "controlplane")) || node.addresses.exists(a, self.exists(e, ip(e) == ip(a)))'';
              messageExpression = ''"the control plane " + node.name + " serves the cluster registry, but the ClusterRegistry's endpoints name none of its static addresses (" + (size(node.addresses) == 0 ? "none" : node.addresses.join(", ")) + "); add one of them to the endpoints and apply the config to every node"'';
            }
          ];
        };
        port = mkOption {
          type = types.ints.between 1024 65535;
          default = 5000;
          description = "TCP port the cluster registry serves on, over HTTPS with the node certificate: 1024 or above, as chalkos-k8s-registry runs without privileges.";
        };
        readerCAs = mkOption {
          type = types.listOf types.nonEmptyStr;
          default = [ ];
          description = "PEM certificates of other clusters' CAs whose node and client certificates may read from the cluster registry, but never write, delete or collect garbage. The cluster's revocation lists and retired names do not apply to them. A node of another cluster pulls with a Registry document for each endpoint that sets ca to this cluster's CA and clientCertificate to cluster. While the other cluster's CA rotates, list both of its CAs.";
        };
      };
    };

    # The unit's port and firewall table. The output is empty on nodes that do not serve the
    # registry.
    chalkos.outputs.k8s-registry = {
      inputs = [
        "ClusterRegistry"
        "Network"
      ];
      render = [
        "${chalkos-k8s}/bin/chalkos-k8s"
        "render"
        "registry"
        mark
      ];
      # nft checks a table with the kernel, which needs CAP_NET_ADMIN. The check gets it in its own
      # user and network namespace. A node that serves no registry has no table.
      check = chalkosLib.check.each "registry.nft" [
        "${pkgs.util-linux}/bin/unshare"
        "--map-root-user"
        "--net"
        nft
        "--check"
        "--file"
        "$FILE"
      ];
    };
    # Starts or stops the registry when the node starts or stops serving it. A change of a Volume
    # mounted at or above the storage also restarts it. Only then does systemd give the new file
    # system to the registry's user and the registry store its images there.
    #
    # The unit is Type=notify, so the restart returns once the registry listens. Later effects, such
    # as the kubelet's, can rely on it.
    chalkos.effects.k8s-registry = {
      outputs = [ "k8s-registry" ];
      when = "${storageMounts "config"} != ${storageMounts "oldConfig"}";
      restart = [ "k8s-registry.service" ];
      start = true;
    };

    # The IDs are pinned so that turning the feature on or off changes neither other users' IDs nor
    # the owner of the registry's files. 333 is unused in NixOS's ids.nix.
    users.users.k8s-registry = {
      isSystemUser = true;
      uid = 333;
      group = "k8s-registry";
      description = "The cluster registry";
    };
    users.groups.k8s-registry.gid = 333;

    # The registry uses the node's certificate for TLS. chalkd restarts the unit when it renews the
    # certificate.
    chalkos.secrets.grantTo."k8s-registry.service" = [ "node" ];

    # Runs only on nodes with a rendered port, as its own user without capabilities. Images are in
    # the state directory. The runtime directory has the Unix socket, which the unit's group may
    # use.
    #
    # A Volume may be mounted at the state directory. The unit therefore starts after the mount, and
    # systemd gives the directory to the unit's user before the start, with everything in it if the
    # owner differs. This also works for a new file system. Stored files can never be executed, even
    # if an exec path or a Volume would allow it.
    systemd.services.k8s-registry = {
      description = "Serve the cluster registry";
      wantedBy = [ "multi-user.target" ];
      after = [
        "chalkos-config.service"
        "network.target"
      ]
      ++ lib.optional firewall "nftables.service";
      # containerd's first pulls of the control plane's images need the registry.
      before = [ "kubelet.service" ];
      unitConfig = {
        ConditionPathExists = "${dir}/registry.env";
        RequiresMountsFor = [ storage ];
      };
      serviceConfig =
        hardened
        // {
          # chalkos-k8s-registry notifies systemd once its port is open.
          Type = "notify";
          User = "k8s-registry";
          Group = "k8s-registry";
          EnvironmentFile = "${dir}/registry.env";
          # Passed as a credential because the registry's user cannot read the output's directory.
          # The file is empty without reader CAs.
          LoadCredential = [ "reader-cas.pem:${dir}/reader-cas.pem" ];
          ExecStart = "${registry} serve --port \${PORT} --socket ${socket} --storage ${storage} --reader-cas \${CREDENTIALS_DIRECTORY}/reader-cas.pem";
          StateDirectory = "k8s-registry";
          StateDirectoryMode = "0700";
          RuntimeDirectory = "k8s-registry";
          RuntimeDirectoryMode = "0750";
          Restart = "on-failure";
          RestartSec = 5;
          RestrictAddressFamilies = [
            "AF_INET"
            "AF_INET6"
            "AF_UNIX"
          ];
        }
        # The table exists only while the registry runs, so a node that stops serving closes the
        # port. The + runs the commands as root with every capability.
        // lib.optionalAttrs firewall {
          ExecStartPre = "+${nft} -f ${dir}/registry.nft";
          ExecStopPost = "-+${nft} delete table inet k8s-registry";
        };
    };

    # The registry's table marks only TCP to its port. firewall.nix defines the other marks.
    networking.firewall.extraInputRules = lib.mkIf firewall "meta mark & ${mark} == ${mark} accept";

    chalkos.hooks = {
      registry-catalog = registryHook "reader";
      # Hooks that change the registry's content need the role admin.
      registry-delete = registryHook "admin";
      registry-gc = registryHook "admin";
    };

    chalkos.orchestration.operations = {
      registry-list = chalkosLib.operation {
        help = "List the images of the cluster registry on every node that serves it";
        steps = [
          (hooks.registry-catalog.on everyNode { })
          (on.engine.render {
            name = "list";
            template = ./registry-list.tmpl;
            values.catalog = cel ''steps["registry-catalog"]'';
            output = {
              name = "images";
              type = "text";
            };
          })
        ];
      };
      registry-delete = chalkosLib.operation {
        help = "Delete an image, with every tag of its manifest, from the cluster registry on every node that serves it";
        args.image = mkOption {
          type = types.str;
          default = "";
          description = "The image, <repository>:<tag> or <repository>@<digest>, its repository below the registry's root, such as docker.io/library/busybox:1.37.0.";
        };
        steps = [
          (hooks.registry-delete.on everyNode {
            args.image = cel "args.image";
            output = {
              name = "deleted";
              type = "text";
            };
          })
        ];
      };
      registry-gc = chalkosLib.operation {
        help = "Free the space of the blobs no image of the cluster registry references, on every node that serves it";
        steps = [
          (hooks.registry-gc.on everyNode {
            output = {
              name = "freed";
              type = "text";
            };
          })
        ];
      };
    };

    chalkos.diagnostics.k8s-registry = {
      description = "Lists the repositories of the cluster registry the node serves, as its catalog does, or says why it does not answer.";
      command = [
        registry
        "catalog"
        socket
      ];
      role = "reader";
      timeout = "10s";
      groups = [ "k8s-registry" ];
    };
  };
}
