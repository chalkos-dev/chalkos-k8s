# The VM check node: a control plane comes up from what chalkos-k8s prepares, and its kubelet
# registers with it. Its first bootstrap fails, a missing static pod is brought back, a config
# change restarts only the static pod it changes, and etcd is recovered after it lost its quorum.
#
# - The image's own renderer renders config.yaml into the output k8s-cluster.
# - test/nodecheck/materials creates the materials of a new cluster's control plane, in the form
#   chalkd grants them to k8s-prepare.
# - chalkos-k8s prepare writes the kubelet's files and the control plane's certificates.
# - The hook bootstrap runs while /run is full. The agent marks the node as bootstrapped and cannot
#   write the static pods of etcd, the API server, the controller manager and the scheduler. The
#   hook answers RETRY with the reason, also when it is called again. Once /run has room, its next
#   call writes the static pods and starts the control plane's loop in the same agent.
# - containerd runs the pods from images imported from nix/testing, without network access.
# - The kubelet registers the Node r1. The check reads it with kubectl and the kubelet's
#   credentials. The Node does not become Ready, because the VM has no CNI.
# - The scheduler's manifest is removed. The node's status then no longer reports the control plane
#   as current. The next start of the agent writes all four manifests again, and only the scheduler
#   gets a new pod sandbox. The kubelet makes a new sandbox for a static pod whose manifest changed.
#   A container says less, because a component that exits on its own gets a new one in the same
#   sandbox. The controller manager does that when it cannot renew its lease in time, as on a slow
#   machine.
# - The check changes a flag of the scheduler, prepares the node again and restarts the kubelet, as
#   chalkd does after a delivery. Again only the scheduler gets a new pod sandbox.
# - The static pods are removed, as by a reboot, and prepare writes them on the bootstrapped node.
# - etcd loses its quorum, because the check adds a second voter that never starts. The kubelet
#   restarts, as by a reboot. It then stops no static pod until it has read its pods from the API
#   server once, and without a quorum it cannot. The hook etcd-recover first refuses a wrong list of
#   lost members. With the right one, etcd runs with r1 as its only member and keeps its IDs and
#   data, and the control plane runs again without --force-new-cluster.
# - Before that, the agent is killed during a first recovery, while etcd runs with
#   --force-new-cluster. The agent that starts next replaces that etcd by one without the flag.
#
# It uses one VM of 2 GiB.
{
  pkgs,
  lib,
  nixos,
  chalkos-k8s,
  images,
}:
let
  # The image with an extra test of config.yaml. The check uses that test's output k8s-cluster.
  tested = nixos.extendModules {
    modules = [
      {
        chalkos.tests.node = {
          node = "r1";
          config = ./config.yaml;
        };
      }
    ];
  };
  cluster = "${tested.config.system.build.chalkosTestResults}/node/outputs/k8s-cluster";
  # The output k8s-cluster after a delivery that changes a flag of the scheduler.
  changedCluster = pkgs.runCommand "k8s-cluster-changed" { nativeBuildInputs = [ pkgs.jq ]; } ''
    cp -rL --no-preserve=mode ${cluster} $out
    jq '.extraArgs["kube-scheduler"].v = "2"' ${cluster}/cluster.json >$out/cluster.json
  '';
  hooks = pkgs.callPackage ../../packages/chalkos-k8s-hooks.nix { };
  # Succeeds if the hook bootstrap answers RETRY with a message that matches the pattern $1. The
  # request is like chalkd's.
  bootstrapRetries = pkgs.writeShellApplication {
    name = "bootstrap-retries";
    runtimeInputs = [
      hooks
      pkgs.jq
    ];
    text = ''
      run='{"hook": "bootstrap"}'
      request='{"apiVersion": "hook.chalkos.dev/v1", "method": "METHOD_RUN", "run": '"$run"'}'
      chalkos-k8s-hooks <<<"$request" | tee /dev/stderr | jq --exit-status --arg pattern "$1" \
        '.run | .result == "RESULT_RETRY" and (.message | test($pattern))'
    '';
  };
  # Calls the hook etcd-recover with the arguments as the lost members until it answers something
  # other than RETRY, and prints that answer. The request is like chalkd's.
  etcdRecover = pkgs.writeShellApplication {
    name = "etcd-recover";
    # As a systemd unit it has no other PATH.
    runtimeInputs = [
      hooks
      pkgs.coreutils
      pkgs.jq
    ];
    text = ''
      run=$(jq --null-input '{hook: "etcd-recover", args: {lost: $ARGS.positional}}' --args "$@")
      request='{"apiVersion": "hook.chalkos.dev/v1", "method": "METHOD_RUN", "run": '"$run"'}'
      while true; do
        answer=$(chalkos-k8s-hooks <<<"$request" | tee /dev/stderr)
        if ! jq --exit-status '.run.result == "RESULT_RETRY"' <<<"$answer" >/dev/null; then
          break
        fi
        sleep 5
      done
      echo "$answer"
    '';
  };
  # Succeeds if the jq expression $1 is true for the node's status, as the agent answers its hooks.
  statusHas = pkgs.writeShellApplication {
    name = "status-has";
    runtimeInputs = [
      pkgs.curl
      pkgs.jq
    ];
    text = ''
      curl --silent --show-error --fail --unix-socket ${run}/agent.sock http://agent/status |
        tee /dev/stderr | jq --exit-status "$1"
    '';
  };
  facts = tested.config.environment.etc."chalkos/flavor-facts.json".source;
  kubelet = tested.config.chalkos.k8s.package;
  materials = pkgs.runCommand "chalkos-k8s-node-check-materials" { } ''
    ${
      chalkos-k8s.overrideAttrs {
        pname = "chalkos-k8s-node-check-materials";
        subPackages = [ "test/nodecheck/materials" ];
        meta.mainProgram = "materials";
      }
    }/bin/materials r1 $out
  '';
  # The images of the control plane's static pods and the pod sandbox, by the pinned references that
  # config.yaml uses.
  pinned = lib.filterAttrs (
    ref: _:
    lib.any (name: lib.hasPrefix name ref) [
      "registry.k8s.io/kube-apiserver:v1.37.3@"
      "registry.k8s.io/kube-controller-manager:v1.37.3@"
      "registry.k8s.io/kube-scheduler:v1.37.3@"
      "registry.k8s.io/etcd:"
      "registry.k8s.io/pause:"
    ]
  ) images.layouts;
  # Packs each image as an OCI archive. Its index names the manifest by tag and by digest, because
  # containerd's ctr import takes the image names from there.
  archive =
    ref: layout:
    let
      named = lib.head (lib.splitString "@" ref);
      # The name without its tag. None of these registries has a port.
      repo = lib.head (lib.splitString ":" named);
      digest = lib.last (lib.splitString "@" ref);
    in
    pkgs.runCommand "image.tar" { nativeBuildInputs = [ pkgs.jq ]; } ''
      cp -r --no-preserve=mode ${layout} layout
      jq --arg tag ${lib.escapeShellArg named} --arg digest ${lib.escapeShellArg "${repo}@${digest}"} \
        '.manifests = [.manifests[0] + {annotations: {"io.containerd.image.name": $tag}},
                       .manifests[0] + {annotations: {"io.containerd.image.name": $digest}}]' \
        layout/index.json >index.json
      mv index.json layout/index.json
      tar -C layout -cf $out .
    '';
  archives = lib.mapAttrsToList archive pinned;
  pause = lib.findFirst (ref: lib.hasPrefix "registry.k8s.io/pause:" ref) null (lib.attrNames pinned);
  run = "/run/k8s";
in
pkgs.testers.runNixOSTest {
  name = "chalkos-k8s-node";
  nodes.machine = {
    virtualisation.memorySize = 2048;
    virtualisation.cores = 2;
    virtualisation.diskSize = 4096;
    boot.kernelModules = [
      "overlay"
      "br_netfilter"
    ];
    boot.kernel.sysctl = {
      "net.ipv4.ip_forward" = 1;
      "net.bridge.bridge-nf-call-iptables" = 1;
      # The kubelet's protectKernelDefaults checks these values. On the image, node.nix and
      # chalkos's appliance set them.
      "vm.overcommit_memory" = 1;
      "vm.panic_on_oom" = 0;
      "kernel.panic" = 10;
      "kernel.panic_on_oops" = 1;
      "kernel.keys.root_maxkeys" = 1000000;
      "kernel.keys.root_maxbytes" = 25000000;
    };
    networking.firewall.enable = false;
    # The kubelet's config uses resolved's resolv.conf, because chalkos's nodes run resolved.
    services.resolved.enable = true;
    environment.systemPackages = [
      pkgs.kubectl
      pkgs.containerd
      pkgs.cri-tools
      pkgs.etcd
    ];
    environment.etc."chalkos/flavor-facts.json".source = facts;
    virtualisation.containerd = {
      enable = true;
      # The settings of containerd.nix without the CNI, which static pods do not need.
      settings = lib.mkForce {
        version = 4;
        plugins."io.containerd.cri.v1.images".pinned_images.sandbox = pause;
        plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runc.options.SystemdCgroup = true;
      };
    };
    # Put the output k8s-cluster where chalkd keeps it on a node.
    systemd.tmpfiles.rules = [
      "d /run/chalkos/outputs 0755 root root -"
      "L+ /run/chalkos/outputs/k8s-cluster - - - - ${cluster}"
      "d ${run} 0755 root root -"
      "d /var/lib/k8s 0755 root root -"
    ];
    # The kubelet as in node.nix. The test starts it once the node is prepared.
    systemd.services.kubelet = {
      description = "Kubernetes kubelet";
      after = [ "containerd.service" ];
      path = [
        pkgs.util-linux
        pkgs.iproute2
      ];
      serviceConfig = {
        EnvironmentFile = [ "${run}/kubelet/flags" ];
        ExecStart = lib.concatStringsSep " " [
          "${kubelet}/bin/kubelet"
          "--config=${run}/kubelet/config.json"
          "--kubeconfig=${run}/kubelet/kubeconfig"
          "--cert-dir=/var/lib/kubelet/pki"
          "$KUBELET_ARGS"
        ];
        Restart = "always";
        RestartSec = 5;
      };
    };
    # The agent as in agent.nix, with the check's materials instead of those chalkd grants and without
    # the sandbox, which only the end-to-end tests cover. The test starts it once the node is prepared.
    systemd.services.k8s-agent = {
      description = "chalkos-k8s agent";
      environment.CREDENTIALS_DIRECTORY = "${materials}";
      serviceConfig = {
        Type = "notify";
        ExecStart = "${lib.getExe chalkos-k8s} agent";
        Restart = "on-failure";
        RestartSec = 5;
      };
    };
  };
  testScript = ''
    import json

    prepare = "CREDENTIALS_DIRECTORY=${materials} ${lib.getExe chalkos-k8s} prepare >&2"
    kubectl = "kubectl --kubeconfig ${run}/kubelet/kubeconfig"
    # A busy machine without KVM can need longer for an answer than crictl's default of 2 seconds.
    crictl = "crictl --timeout 60s --runtime-endpoint unix:///run/containerd/containerd.sock"
    bootstrap_retries = "${lib.getExe bootstrapRetries}"
    status_has = "${lib.getExe statusHas}"
    etcdctl = (
        "etcdctl --command-timeout 30s --endpoints https://127.0.0.1:2379"
        " --cacert ${run}/pki/etcd/ca.crt --cert ${run}/pki/apiserver-etcd-client.crt"
        " --key ${run}/pki/apiserver-etcd-client.key"
    )
    components = ["etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler"]


    def ready_sandbox(component: str) -> str:
        return machine.succeed(
            f"{crictl} pods --quiet --state ready --name '^{component}-r1$'"
        ).strip()


    def manifest(component: str) -> tuple[str, str]:
        """Returns when the component's manifest was written, and the hash of its content."""
        path = f"${run}/manifests/{component}.json"
        written = machine.succeed(f"stat --format %y {path}").strip()
        return written, machine.succeed(f"sha256sum <{path}").strip()


    def etcd_members() -> tuple[str, list[str]]:
        """Returns the IDs of the etcd cluster and of its members, in hex as the hooks give them."""
        listed = json.loads(machine.succeed(f"{etcdctl} member list --write-out json"))
        members = [f"{member['ID']:x}" for member in listed["members"]]
        return f"{listed['header']['cluster_id']:016x}", members


    def lose_quorum() -> str:
        """Takes etcd's quorum away, restarts the kubelet, and returns the ID of the lost voter."""
        # No machine has this address of the test network. The voter counts for the quorum from now
        # on. It has no name, because it never starts, so the hook knows it by its ID.
        added = machine.succeed(
            f"{etcdctl} member add lost --peer-urls https://192.168.1.99:2380 --write-out json"
        )
        machine.wait_until_fails(f"{etcdctl} get /check/before-the-loss >&2", timeout=300)
        machine.succeed("systemctl restart kubelet.service")
        return f"{json.loads(added)['member']['ID']:x}"


    def check_recovered(when: str) -> None:
        """Checks that etcd has only r1, with its IDs and data, and that nothing sets the flag."""
        recovered_etcd = etcd_members()
        assert recovered_etcd == (cluster_id, member_ids), f"etcd after {when}: {recovered_etcd}"
        kept = machine.succeed(f"{etcdctl} get --print-value-only /check/before-the-loss").strip()
        assert kept == "kept", f"the key from before the loss is now {kept!r} after {when}"
        # With the flag, a restart of etcd would remove the members that joined since.
        for component in components:
            rendered = machine.succeed(f"cat ${run}/manifests/{component}.json")
            assert "force-new-cluster" not in rendered, f"{component} has the flag after {when}"
        process = machine.succeed("pgrep --exact --list-full etcd")
        assert "force-new-cluster" not in process, f"etcd runs with the flag after {when}: {process}"
        machine.wait_until_succeeds(f"{status_has} .controlPlaneCurrent", timeout=600)


    def etcd_recover(lost: str) -> dict:
        """Returns the final answer of the hook etcd-recover for the lost member."""
        # A recovery that fails has several steps of up to three minutes each.
        answer = machine.succeed(f"${lib.getExe etcdRecover} {lost}", timeout=1500)
        return json.loads(answer)["run"]


    machine.wait_for_unit("containerd.service")
    ${lib.concatMapStrings (a: ''
      machine.succeed("ctr -n k8s.io images import ${a}")
    '') archives}
    machine.succeed(prepare)
    machine.succeed("systemctl start k8s-agent.service")

    # The marker and the pinned addresses are on VAR, so a full /run only stops the static pods. The
    # manifests get a full file system of their own. In /run, another process could free enough space
    # for one of them.
    machine.succeed(
        "mkdir -p ${run}/manifests",
        "mount -t tmpfs -o size=4k tmpfs ${run}/manifests",
    )
    machine.fail("dd if=/dev/zero of=${run}/manifests/filler bs=4096")
    machine.fail("dd if=/dev/zero of=/run/filler bs=4096")
    no_space = "^render the static pods: .*no space left on device$"
    machine.wait_until_succeeds(f"{bootstrap_retries} '{no_space}'", timeout=60)
    machine.succeed("test -f /var/lib/k8s/bootstrapped")
    machine.succeed(f"{bootstrap_retries} '{no_space}'")
    machine.fail("ls ${run}/manifests/*.json")

    machine.succeed("umount ${run}/manifests", "rm /run/filler")
    # etcd does not answer yet, because the kubelet is not started.
    machine.succeed(f"{bootstrap_retries} '^the bootstrapped node.s etcd: '")
    for component in components:
        machine.succeed(f"test -f ${run}/manifests/{component}.json")
    machine.succeed("systemctl start kubelet.service")
    # On a busy machine, the API server needs minutes until it has created its roles and answers.
    machine.wait_until_succeeds(f"{kubectl} get node r1 >&2", timeout=600)
    # The loop applies chalkos's add-ons. A restart of the agent starts the loop too, so only an
    # agent that did not restart shows that the bootstrap started it.
    machine.wait_until_succeeds(f"{status_has} .addonsApplied", timeout=600)
    restarts = machine.succeed("systemctl show --property NRestarts --value k8s-agent.service")
    assert restarts.strip() == "0", f"the agent restarted {restarts.strip()} times"
    # Without a CNI the Node never becomes Ready, so the hook gets no further than this answer.
    not_ready = "^etcd cluster [0-9a-f]+; its Node is not Ready yet: False$"
    machine.wait_until_succeeds(f"{bootstrap_retries} '{not_ready}'", timeout=600)

    # The add-ons' pods never run, because their images are not in the VM.
    ready = "{.items[*].status.containerStatuses[0].ready}"
    machine.wait_until_succeeds(
        f"test \"$({kubectl} -n kube-system get pods --field-selector spec.nodeName=r1"
        f" -l tier=control-plane -o jsonpath='{ready}')\" = 'true true true true'",
        timeout=600,
    )
    machine.wait_until_succeeds(f"{status_has} .controlPlaneCurrent", timeout=600)
    before = {component: ready_sandbox(component) for component in components}
    print(f"the static pods' sandboxes before the scheduler's manifest is removed: {before}")
    assert all(before.values()), "a static pod has no ready sandbox"
    manifests_before = {component: manifest(component) for component in components}

    # The agent also looks for missing static pods on its own, first at a random time in the six
    # minutes after its start. It does not write them while a preparation holds this lock.
    machine.succeed(
        "systemd-run --unit=pki-lock flock ${run}/.pki.lock ${pkgs.coreutils}/bin/sleep infinity"
    )
    machine.wait_until_fails("flock --nonblock ${run}/.pki.lock true", timeout=60)
    machine.succeed("rm ${run}/manifests/kube-scheduler.json")
    not_rendered = '.controlPlane == "its static pods are not rendered from its files yet"'
    machine.wait_until_succeeds(
        f"{status_has} '(.controlPlaneCurrent | not) and {not_rendered}'", timeout=120
    )
    # The agent starts only after the scheduler has stopped. Otherwise the kubelet could miss that
    # the manifest was gone, and keep the sandbox. The assignment keeps crictl's exit status, so a
    # crictl that fails does not look like a scheduler that stopped.
    scheduler = f"sandbox=$({crictl} pods --quiet --state ready --name '^kube-scheduler-r1$')"
    machine.wait_until_succeeds(f"{scheduler} && test -z \"$sandbox\"", timeout=600)

    machine.succeed("systemctl stop k8s-agent.service pki-lock.service")
    machine.succeed("systemctl start k8s-agent.service")
    # The scheduler's new sandbox shows that the kubelet has read the manifests again.
    machine.wait_until_succeeds(
        f"{scheduler} && test -n \"$sandbox\""
        f" && test \"$sandbox\" != '{before['kube-scheduler']}'",
        timeout=600,
    )
    for component in components:
        written, content = manifest(component)
        written_before, content_before = manifests_before[component]
        assert written != written_before, f"the manifest of {component} was not written again"
        assert content == content_before, f"the manifest of {component} has other content"
    # There is no event for a restart that does not happen, so this waits a fixed time. The kubelet
    # gives a static pod 30 seconds to stop, so a restart of another one shows by then.
    machine.sleep(60)
    after = {component: ready_sandbox(component) for component in components}
    print(f"the static pods' sandboxes after all manifests were written again: {after}")
    for component in ["etcd", "kube-apiserver", "kube-controller-manager"]:
        assert after[component] == before[component], (
            f"{component} got a new pod sandbox, although its manifest has the same content"
        )
    machine.wait_until_succeeds(f"{status_has} .controlPlaneCurrent", timeout=600)

    machine.succeed("ln -sfn ${changedCluster} /run/chalkos/outputs/k8s-cluster")
    machine.succeed("systemctl stop kubelet.service")
    machine.succeed(prepare)
    machine.succeed("systemctl start kubelet.service")
    # The scheduler's new sandbox shows that the kubelet has read the manifests again. Without it the
    # other sandboxes could still be the old ones only because the kubelet did nothing yet.
    machine.wait_until_succeeds(
        f"{scheduler} && test -n \"$sandbox\""
        f" && test \"$sandbox\" != '{after['kube-scheduler']}'",
        timeout=600,
    )
    # As above, a restart of another static pod shows by then.
    machine.sleep(60)
    changed = {component: ready_sandbox(component) for component in components}
    print(f"the static pods' sandboxes after the change: {changed}")
    for component in ["etcd", "kube-apiserver", "kube-controller-manager"]:
        assert changed[component] == after[component], (
            f"{component} got a new pod sandbox, although only a flag of the scheduler changed"
        )

    # A boot finds the marker and no static pods, and prepare writes them.
    machine.succeed("systemctl stop k8s-agent.service kubelet.service")
    machine.succeed("rm -r ${run}/manifests")
    machine.succeed(prepare)
    machine.succeed("test -f ${run}/manifests/kube-apiserver.json")

    machine.succeed("systemctl start kubelet.service k8s-agent.service")
    machine.wait_until_succeeds(f"{status_has} .controlPlaneCurrent", timeout=600)
    machine.succeed(f"{etcdctl} put /check/before-the-loss kept >&2")
    cluster_id, member_ids = etcd_members()
    print(f"etcd before the loss: cluster {cluster_id}, members {member_ids}")
    assert len(member_ids) == 1, "etcd has more members than r1"

    # The agent dies while etcd runs with the flag. It is paused first, so that etcd has removed the
    # other member by then, and the agent has not gone on. The pattern does not match its own shell.
    lost_id = lose_quorum()
    machine.succeed(
        "systemd-run --unit=interrupted-recovery --property=StandardOutput=file:/tmp/interrupted.json"
        f" ${lib.getExe etcdRecover} {lost_id}"
    )
    machine.succeed(
        "until pgrep --full '[f]orce-new-cluster' >&2; do sleep 0.1; done"
        " && systemctl kill --signal STOP k8s-agent.service",
        timeout=600,
    )
    machine.wait_until_succeeds(f"{etcdctl} get /check/before-the-loss >&2", timeout=300)
    machine.succeed("pgrep --full '[f]orce-new-cluster' >&2")
    machine.succeed("systemctl kill --signal KILL k8s-agent.service")
    machine.wait_until_fails("systemctl is-active interrupted-recovery.service", timeout=900)
    interrupted = json.loads(machine.succeed("cat /tmp/interrupted.json"))["run"]
    # The hook asks the next agent again. By then nothing is left to recover.
    assert interrupted["result"] == "RESULT_DENIED", f"the interrupted recovery: {interrupted}"
    assert interrupted["reason"]["reason"] == "OWN_MEMBER", f"the interrupted recovery: {interrupted}"
    machine.succeed(
        "journalctl --unit k8s-agent.service --grep 'after an interrupted recovery' >&2"
    )
    machine.wait_until_succeeds(f"{status_has} .controlPlaneCurrent", timeout=600)
    check_recovered("the interrupted recovery")

    lost_id = lose_quorum()
    refused = etcd_recover("cp2")
    assert refused["result"] == "RESULT_DENIED", f"a wrong list of lost members: {refused}"
    assert refused["reason"]["reason"] == "LOST_MEMBERS", f"a wrong list of lost members: {refused}"
    assert lost_id in refused["message"], f"the refusal does not name {lost_id}: {refused}"

    recovered = etcd_recover(lost_id)
    assert recovered["result"] == "RESULT_OK", f"the recovery of etcd: {recovered}"
    assert "runs on r1 alone" in recovered["message"], f"the message lacks the node: {recovered}"
    facts = recovered["facts"]
    assert facts["clusterId"] == cluster_id, f"the recovery answers another cluster: {facts}"
    assert facts["member"]["id"] == member_ids[0], f"the recovery answers another member: {facts}"
    assert [member["id"] for member in facts["removed"]] == [lost_id], (
        f"the recovery did not remove only {lost_id}: {facts}"
    )

    check_recovered("the recovery")
  '';
}
