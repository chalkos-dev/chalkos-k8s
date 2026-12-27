# The comments # --8<-- mark the section the docs include.

# The flavor's part of the orchestration descriptor. The control planes, which are Nodes of type
# controlplane, coordinate the cluster: they receive every material with its key; see secrets.nix.
#
# Bring-up. chalkctl config apply brings up a cluster that the secrets file does not record as
# initialized. The first control plane by name gets its materials and runs bootstrap, which
# initialises etcd and starts the control plane. bootstrap answers once the node meets the cluster's
# health expectations, and chalkctl records the etcd cluster's ID it returns as the cluster's.
#
# The other nodes then get their materials. Control planes join one at a time, because etcd adds
# only one learner at a time. The next one starts once the previous one is an etcd voter, its Node
# is Ready and its control-plane pods are current. Workers join five at a time and count as joined
# once their Node is Ready. The join gives chalkctl no endpoints to check: the node's agent waits
# for the API server itself, and chalkctl may be unable to reach the API's address, as from a lab's
# host or behind NAT.
#
# Rollout. Upgrades, reboots and deliveries take the control planes first and one at a time if their
# image or the API server in their config changes. A change of the API server is planned in stages.
# Among the control planes, and among the other nodes, one that an earlier run left cordoned goes
# first.
#
# - Before a control plane reboots or its API server restarts, etcd must keep its quorum without it.
#   Another control plane checks that.
# - Before a reboot, the control plane reserves etcd's restart and hands etcd's leadership away. It
#   keeps the reservation until its member is a healthy voter again. A delivery that may restart etcd
#   takes the reservation too.
# - A node of the cluster is drained before its reboot and uncordoned after it.
# - Between waves, the cluster's health is read from etcd, the API servers and the Nodes.
{
  chalkosLib,
  config,
  lib,
  ...
}:
let
  inherit (chalkosLib) cel on;
  inherit (config.chalkos) hooks;
  # Only control planes that are etcd members can answer for etcd and the API server.
  member = "role.coordinator && node.status.k8s.etcd.member";
  anyControlPlane = on.anyOf (cel member);
  anyOtherControlPlane = on.anyOf (cel "${member} && node.name != target.name");
  # Whether the change gives the target another API server version than its running config,
  # including patch releases.
  boundedVersion = ''change.k8s.apiServer != "" && target.status.k8s.versions.apiServer != change.k8s.apiServer'';
  # Whether an earlier run left the node cordoned. The fact is absent if it did not, and on an older
  # image.
  cordoned = "has(node.status.k8s.upgradeCordoned) && node.status.k8s.upgradeCordoned";
  inherit (config.chalkos.k8s.cni) daemonSets;
  # Whether the change gives k8s-prepare other documents. It may then restart etcd, for new
  # certificates, a flag or an image.
  prepares = "change.documents.exists(d, d.kind in ${builtins.toJSON config.chalkos.outputs.k8s-cluster.inputs})";
  # Whether only the target degrades the cluster's health, through its etcd member, API server or
  # Node.
  targetOnly = ''
    facts.etcd.voters.filter(v, !v.healthy).all(v, v.name == target.name) &&
    facts.apiServers.filter(a, !a.ready).all(a, a.node == target.name) &&
    facts.nodes.filter(n, !n.ready).all(n, n.name == target.name)'';
  voters = "cluster.nodes.filter(n, n.status.k8s.etcd.voter).size()";
  # The specs of the documents of one kind, from every node that has one.
  specs =
    kind:
    ''cluster.nodes.filter(n, n.desired.config.documents.exists(d, d.kind == "${kind}")).map(n, n.desired.config.documents.filter(d, d.kind == "${kind}")[0].spec)'';
  sameOnEveryNode = kind: {
    name = "same-${lib.toLower kind}";
    rule = cel "cel.bind(specs, ${specs kind}, specs.all(s, s == specs[0]))";
    message = cel ''"the nodes' ${kind} documents differ; every node of a cluster holds the same ${kind} spec"'';
  };
  oncePerNode = kind: {
    name = "one-${lib.toLower kind}";
    rule = cel ''cluster.nodes.all(n, n.desired.config.documents.filter(d, d.kind == "${kind}").size() <= 1)'';
    message = cel ''"a node holds more than one ${kind} document"'';
  };
in
{
  chalkos.orchestration = {
    facts = hooks.facts;
    plan = hooks.plan;
    status.hook = hooks.status;
    roles = {
      coordinator = cel ''node.config.documents.exists(d, d.kind == "Node" && d.spec.type == "controlplane")'';
      member = cel ''node.status.k8s.phase in ["bootstrapped", "joined"]'';
      vipHolder = cel "node.status.k8s.vip.holder";
    };
    holdNote = "cordoned";
    messages.noCoordinator = "%s is drained through a control plane, but the cluster has none to ask; pass --file, or give a control plane's address with --address";
    changes.apiServer = cel ''
      desired.config.documents.exists(d, d.kind == "Cluster")
        ? string(imageVersion(desired.config.documents.filter(d, d.kind == "Cluster")[0].spec.images.apiServer))
        : ""'';
    # --8<-- [start:order]
    order = [
      {
        select = cel "role.coordinator && ${cordoned}";
        maxParallel = 1;
      }
      {
        select = cel "role.coordinator";
        maxParallel = 1;
        when = cel "change.image || (${boundedVersion})";
      }
      { select = cel cordoned; }
      { select = cel "true"; }
    ];
    # --8<-- [end:order]
    health = {
      node = [ hooks.node-health ];
      cluster = [
        (hooks.etcd-health.on anyControlPlane { })
        (hooks.api-servers.on anyControlPlane { })
      ];
      expect = cel ''
        facts.etcd.voters.all(v, v.healthy) && facts.etcd.learners.size() == 0 && facts.etcd.leader != "" &&
        facts.apiServers.all(a, a.ready) && facts.nodes.all(n, n.ready)'';
      settle = "1m";
      tolerate.maxUnhealthyNodes = 0;
    };
    phases = {
      # --8<-- [start:reboot]
      beforeReboot = {
        gates = [
          (hooks.etcd-quorum.on anyOtherControlPlane {
            when = cel "role.coordinator";
            args = {
              node = cel "target.name";
              reboot = true;
            };
            disruptive = {
              when = cel "target.status.k8s.etcd.voter && ${voters} < 3";
              reason = cel ''"etcd loses its quorum while " + target.name + " reboots, and the cluster's API is down meanwhile"'';
            };
          })
        ];
        actions = [
          # The reboot restarts the node's etcd member. Reserve that restart until the member is
          # back, so that no renewal or other reboot restarts another member meanwhile. The hook
          # reserves nothing if the node is not a member or if there are fewer than three voters.
          (hooks.etcd-restart-reserve.on anyControlPlane {
            when = cel "role.coordinator";
            args.node = cel "target.name";
          })
          (hooks.etcd-move-leader.on anyOtherControlPlane {
            # A single voter cannot hand its leadership to anyone.
            when = cel "role.coordinator && target.status.k8s.etcd.leader && ${voters} > 1";
            args = {
              away = cel "target.name";
              leader = "";
            };
          })
          (hooks.drain.on anyControlPlane {
            when = cel "role.member";
            args = {
              node = cel "target.name";
              deleteEmptyDir = cel "flags.deleteEmptyDir";
            };
          })
          # Let another control plane take over the VIPs while this node's API server still answers.
          # Otherwise they stay here until the shutdown stops the API server and the lease expires.
          (hooks.vip-release.on on.target { when = cel "role.vipHolder"; })
        ];
        timeout = "1m";
        onTimeout = "fail";
        expectDegraded = {
          when = cel targetOnly;
          for = "15m";
        };
      };
      ready.gates = [
        (hooks.node-ready.on on.target {
          when = cel "role.member";
          args = lib.optionalAttrs (daemonSets != [ ]) { inherit daemonSets; };
        })
      ];
      afterReboot.actions = [
        (hooks.uncordon.on anyControlPlane {
          when = cel "role.member";
          completion = true;
          args.node = cel "target.name";
        })
        # Releases the reservation once the node's etcd member is a healthy voter again and no
        # certificate renewal is about to restart it. It also runs when the run stops or fails
        # before the reboot. If the node never comes back, the reservation ends when its lease
        # expires.
        (hooks.etcd-restart-release.on anyControlPlane {
          when = cel "role.coordinator";
          completion = true;
          args.node = cel "target.name";
        })
        # Ends the stand-down of vip-release if the reboot was called off. Otherwise the node stays
        # out of the VIP election for ten minutes. The run reads the node's facts before it holds
        # the node and again only after a reboot. If the same run calls the reboot off, the node
        # therefore still has the role vipHolder here, although it handed the VIPs off. After a
        # reboot there is no stand-down to end.
        #
        # If a run is killed after vip-release, the next one reads the facts anew, and by them the
        # node is no longer the holder. If that run calls the reboot off, it skips the action, and
        # the ten minutes pass.
        #
        # A rollback, or an upgrade called off before the reboot, runs this descriptor on a node
        # with an older image, which may lack the hook and then has no fact vip.resume.
        #
        # Only the target itself can answer, and the release of a node stops at the first action
        # that fails. So the action comes last, and it runs only for a holder. If the holder cannot
        # be reached, the run reports it as still held, although the actions above released it.
        (hooks.vip-resume.on on.target {
          when = cel "role.vipHolder && has(target.status.k8s.vip.resume)";
          completion = true;
        })
      ];
      # --8<-- [end:reboot]
      beforeDelivery = {
        gates = [
          (hooks.etcd-quorum.on anyOtherControlPlane {
            when = cel "role.coordinator && (${boundedVersion})";
            args = {
              node = cel "target.name";
              reboot = false;
            };
            disruptive = {
              when = cel "target.status.k8s.etcd.voter && ${voters} < 3";
              reason = cel ''"the API server of " + target.name + " restarts, and with fewer than three control planes the cluster's API may be unavailable meanwhile"'';
            };
          })
        ];
        actions = [
          (hooks.etcd-restart-reserve.on anyControlPlane {
            when = cel "role.coordinator && target.status.k8s.etcd.member && ${prepares}";
            args.node = cel "target.name";
          })
        ];
        timeout = "1m";
        onTimeout = "fail";
      };
      # chalkctl node remove: before a node's name is retired, drain the node through another
      # control plane. A control plane also leaves etcd.
      remove.actions = [
        (hooks.drain.on (on.anyOf (cel "role.coordinator && node.name != target.name")) {
          # A node that never registered has no Node to drain.
          done = [ "NO_NODE" ];
          args = {
            node = cel "target.name";
            deleteEmptyDir = true;
          };
        })
        (hooks.etcd-leave.on on.target {
          when = cel "role.coordinator";
          done = [ "LEFT_ETCD" ];
          args = {
            throughOthers = false;
            leader = "";
          };
        })
      ];
      # For a retired name, a control plane adds it to the API server's admission policy, which then
      # refuses it, and deletes its Node. The node of that name is never asked: a control plane that
      # was just removed is still in the cluster file, but its API server has stopped. A cutoff needs
      # no change in Kubernetes.
      revoke.actions = [
        (hooks.revoke.on (on.anyOf (cel "role.coordinator && node.name != entry.name")) {
          when = cel "entry.retired";
          args = {
            node = cel "entry.name";
            retired = cel "entry.retired";
          };
        })
      ];
      delivered = {
        # With files, the gate waits until etcd runs with the flags and files of this delivery.
        # Without it, the gate could pass and the reservation end before the kubelet restarts etcd.
        gates = [ (hooks.components-current.on on.target { args.files = true; }) ];
        actions = [
          (hooks.etcd-restart-release.on anyControlPlane {
            when = cel "role.coordinator && role.member";
            args.node = cel "target.name";
          })
        ];
        expectDegraded = {
          when = cel targetOnly;
          for = "5m";
        };
      };
    };
    flags = {
      deleteEmptyDir = {
        type = "bool";
        default = false;
        help = "evict pods with emptyDir volumes too, deleting their data";
      };
      # The plan hook reads this flag from its arguments.
      allowDowngrade = {
        type = "bool";
        default = false;
        help = "deliver an API server one minor older than the newest the control planes run, to undo an upgrade that some control planes have not reached";
      };
    };
    consistency = [
      (sameOnEveryNode "Cluster")
      (sameOnEveryNode "Flannel")
      (oncePerNode "Cluster")
      (oncePerNode "Flannel")
    ];
    status.columns = [
      {
        name = "APISERVER";
        value = cel "node.status.k8s.versions.apiServer";
      }
      {
        name = "KUBELET";
        value = cel "node.status.k8s.versions.kubelet";
      }
    ];
    # --8<-- [start:bring-up]
    bootstrap = {
      select = cel "role.coordinator";
      actions = [ (hooks.bootstrap.on on.target { }) ];
      clusterId = cel "steps.bootstrap.facts.clusterId";
      clusterIdOf = cel "node.status.k8s.etcd.clusterId";
    };
    join = {
      order = [
        {
          select = cel "role.coordinator";
          maxParallel = 1;
        }
        {
          select = cel "!role.coordinator";
          maxParallel = 5;
        }
      ];
      # A node has joined once it meets the cluster's health expectations: its Node is Ready and, on
      # a control plane, it is an etcd voter whose control-plane pods are current and Ready.
      joined = cel ''
        node.status.k8s.nodeReady == "True" &&
          (!role.coordinator || node.status.k8s.etcd.voter && node.status.k8s.controlPlanePodsCurrent)'';
      countsForQuorum = cel "node.status.k8s.etcd.voter";
    };
    # --8<-- [end:bring-up]
  };
  # Runs the scenarios in sim against the descriptor and hook table, in virtual time.
  chalkos.tests.bring-up = chalkosLib.simulation { scenarios = ./sim; };
}
