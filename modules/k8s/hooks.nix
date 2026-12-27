# The comments # --8<-- mark the section the docs include.

# The flavor's hooks. chalkos-k8s-hooks serves them, mostly by asking the agent over its socket:
#
#   - check-delivery checks a delivery to the node. It refuses materials that do not match the type
#     in the Node document, and a worker's kubelet certificate for another node. The delivery waits
#     while the agent adds the node's etcd member.
#   - facts returns the node's facts, which the descriptor reads as node.status.k8s.
#   - node-health checks the node's part in its cluster during the boot's health check.
#   - bootstrap initialises the cluster on its first control plane.
#   - status is the node's section of chalkctl status and its tab on the console.
#   - etcd-members, etcd-leave, etcd-remove-member, etcd-recover, etcd-restart-lock and
#     etcd-restart-unlock are for the operations of operations.nix. They list etcd's members, take
#     this node or another member out of etcd, make this node etcd's only member after the others
#     were lost, and show or delete etcd's restart reservation.
#   - plan, etcd-quorum, etcd-health, api-servers, node-ready and components-current are what a
#     rollout reads, see orchestration.nix.
#   - drain, uncordon, etcd-move-leader, etcd-restart-reserve, etcd-restart-release, vip-release
#     and vip-resume are a rollout's actions. The last two use the socket of chalkos-k8s vip.
#   - revoke shuts a retired name out of the cluster: the API server's admission policy refuses it
#     and its Node is deleted.
#   - renew-kubelet-serving, restart-addons, reencrypt-secrets and token-secrets are steps of the
#     rotations in rotations.nix. Their finishes wait for the guards pods-trust-ca, tokens-current
#     and encrypted-current.
#
# registry.nix declares the cluster registry's hooks, which use the registry's socket.
#
# The hooks run as root without capabilities, because only root can use the agent's socket. The
# hardened sandbox allows Unix sockets.
{
  chalkosLib,
  config,
  lib,
  pkgs,
  ...
}:
let
  chalkos-k8s-hooks = pkgs.callPackage ../../nix/packages/chalkos-k8s-hooks.nix { };
  program = [ (lib.getExe chalkos-k8s-hooks) ];
  # With BGP, status also reads the node's sessions from FRR through vtysh, while the output k8s-frr
  # has its speaker marker. The group frrvty gives access to FRR's sockets. The sandbox hides
  # /run/chalkos, so the output's directory is bound back in. It may be missing, as in maintenance
  # mode.
  bgp = config.chalkos.k8s.bgp.enable;
  status = chalkosLib.hook {
    program =
      program
      ++ lib.optionals bgp [
        "-vtysh"
        "${config.chalkos.router.frr.package}/bin/vtysh"
        "-speaker"
        config.chalkos.router.frr.marker
      ];
    role = "reader";
    sandbox =
      chalkosLib.sandbox.hardened
      // lib.optionalAttrs bgp {
        SupplementaryGroups = [ "frrvty" ];
        BindReadOnlyPaths = [ "-${config.chalkos.outputs.k8s-frr.dir}" ];
      };
  };
in
{
  chalkos.hooks = {
    # --8<-- [start:declared]
    check-delivery = chalkosLib.hook { inherit program; };
    facts = chalkosLib.hook {
      inherit program;
      role = "reader";
    };
    node-health = chalkosLib.hook {
      inherit program;
      role = "reader";
    };
    # Starting a cluster needs the role admin.
    bootstrap = chalkosLib.hook {
      inherit program;
      role = "admin";
    };
    # --8<-- [end:declared]
    inherit status;
    etcd-members = chalkosLib.hook {
      inherit program;
      role = "reader";
    };
    # Hooks that change the cluster's etcd need the role admin.
    etcd-leave = chalkosLib.hook {
      inherit program;
      role = "admin";
    };
    etcd-remove-member = chalkosLib.hook {
      inherit program;
      role = "admin";
    };
    etcd-recover = chalkosLib.hook {
      inherit program;
      role = "admin";
    };
    etcd-restart-lock = chalkosLib.hook {
      inherit program;
      role = "reader";
    };
    # Lets restarts of etcd members continue after a node was lost while it held the reservation.
    etcd-restart-unlock = chalkosLib.hook {
      inherit program;
      role = "admin";
    };
    # Shutting a name out of the cluster needs the role admin.
    revoke = chalkosLib.hook {
      inherit program;
      role = "admin";
    };
  }
  //
    lib.genAttrs [ "plan" "etcd-quorum" "etcd-health" "api-servers" "node-ready" "components-current" ]
      (
        _:
        chalkosLib.hook {
          inherit program;
          role = "reader";
        }
      )
  # What the rotations read.
  //
    lib.genAttrs
      [
        "token-secrets"
        "pods-trust-ca"
        "tokens-current"
        "encrypted-current"
      ]
      (
        _:
        chalkosLib.hook {
          inherit program;
          role = "reader";
        }
      )
  # The rotations' steps change the whole cluster, so they need the role admin.
  // lib.genAttrs [ "renew-kubelet-serving" "restart-addons" "reencrypt-secrets" ] (
    _:
    chalkosLib.hook {
      inherit program;
      role = "admin";
    }
  )
  # A rollout's actions. The role operator is enough for them.
  //
    lib.genAttrs
      [
        "drain"
        "uncordon"
        "etcd-move-leader"
        "etcd-restart-reserve"
        "etcd-restart-release"
        "vip-release"
        "vip-resume"
      ]
      (
        _:
        chalkosLib.hook {
          inherit program;
          role = "operator";
        }
      );
  chalkos.nodeHooks.deliveryCheck = config.chalkos.hooks.check-delivery;
}
