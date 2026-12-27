---
title: "The agent, the hooks and operations"
description: "Chapter 7 of the course: the Go programs of chalkos-k8s, the agent's loops and socket, and how a hook and an operation reach them"
---

# The agent, the hooks and operations

Chapter 7 of [the course](../index.md#the-course), and the last one. It takes about 45 minutes:
20 for this page and 25 for its readings. The homework is optional.

## The problem

The chapters before this one named a hook whenever something had to happen in the cluster.
`bootstrap` started it, `etcd-quorum` held a reboot back, and `drain` emptied a node. [Extension
points and flavors](https://chalkos.dev/how-it-works/course/extension-points-and-flavors/), the last
chapter of the chalkos course, showed the frame around them: chalkd starts a hook as a program for
one call, and chalkctl reads the operations of a flavor from its image.

Kubernetes does not fit into one call. A control plane applies its add-ons, approves the kubelets'
serving certificates and renews its own certificates when nobody asks. A node that joins etcd
must not be interrupted while it is a learner. All of this needs the cluster's CAs, and a hook
program runs in a sandbox without them.

This chapter shows where the work that outlives a call runs, how a hook reaches it, and how a
command on the operator's machine ends at etcd on a node with no code of the flavor in chalkctl
or in chalkd.

## The picture

chalkos-k8s is three programs. `chalkos-k8s` is one binary with a command for each job: the
renderer, the oneshot units of a boot, and the two processes that stay, `agent` and `vip`.
`chalkos-k8s-hooks` serves all 35 hooks of the flavor. `chalkos-k8s-registry` is the cluster
registry. The repository builds no chalkctl and no chalkd, and neither has a plugin for it.

The agent holds what a call cannot. It runs as `k8s-agent.service`, reads the cluster from the
output `k8s-cluster` and the materials from its credentials, and runs loops. Which loops run
depends on the node:

- A worker runs none. Its agent only answers.
- A bootstrapped control plane runs the control plane's loop and the certificate renewal.
- A control plane that is neither bootstrapped nor has left etcd runs the join. Once the node is a
  voter, the join starts the control plane's loop.

The control plane's loop reads the credentials each time it starts. It waits for the API server
and applies the add-ons and the objects of the `Addon` documents, again every 10 seconds until
the apply succeeds. Beside the apply it approves kubelet serving certificates. When the loop
fails, the agent starts it again after 5 seconds, then after twice as long each time, up to a
minute. A reload of the unit loads the credentials again and starts the loop again at once, in the
same process.

A hook is a thin client. The agent answers JSON over HTTP on the Unix socket
`/run/k8s/agent.sock`, which only root can open. A hook turns the arguments of its call into one
or two requests and the agent's answer into `OK`, `RETRY` or `DENIED`. The agent separates a
refusal from a failure: a refusal carries a reason and gets the status 409, and the hook answers
`DENIED` with that reason. In most hooks any other failure becomes `RETRY`, so the caller asks
again.

An operation is data. `chalkctl k8s etcd-members` exists because the descriptor of the image
declares it. Its steps call hooks on nodes that a CEL expression selects, or issue and render on
the operator's machine. chalkctl runs the steps itself, and the flavor adds no code to it.

Choose a part to read what starts it, what it reads and what it calls.

<figure class="course-figure" id="fig-programs">
--8<-- "docs/how-it-works/course/figures/programs-on-a-node.svg"
<figcaption>The programs of chalkos-k8s on a control plane, and the three files chalkctl works from. An arrow points from a program to what it calls, runs, reads or writes.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-programs" markdown>

chalkctl { data-part="chalkctl" data-lit="f-descriptor descriptor f-secrets secrets f-api chalkd" }
:   The stock chalkctl of chalkos. `chalkctl k8s` and its alias `chalkctl kubernetes` exist
    because the descriptor names them in `commands.names`. chalkctl calls a hook through the node
    API of the node's chalkd, with its client certificate. It never talks to the agent, to etcd or
    to the API server itself.

Descriptor and hook table { data-part="descriptor" data-lit="chalkctl f-descriptor hooks" }
:   Two files of the image, built from `modules/k8s/orchestration.nix`, `operations.nix`,
    `rotations.nix`, `hooks.nix` and `registry.nix`. The descriptor holds the roles, the phases of
    a run, the rotations and the operations. The hook table holds each hook's program, role and
    sandbox. The image's build asks the program to describe its hooks, and fails if the table
    names a hook the program does not serve.

Secrets file { data-part="secrets" data-lit="chalkctl f-secrets" }
:   Holds the cluster's CAs with their keys. A step `on.engine.issue` issues from one of them on
    the operator's machine. The operation `kubeconfig` has only such steps: it issues a client
    certificate from the material `ca`, renders `kubeconfig.tmpl` and calls no node.
    [Certificates and kubeconfigs](certificates-and-kubeconfigs.md) follows that certificate.

chalkd { data-part="chalkd" data-lit="f-api f-run hooks f-render renderer outputs credentials" }
:   The chalkd of every image, with no code of the flavor. For a call of a hook it looks the hook
    up in the image's hook table, checks that the caller's role allows the hook's role, and starts
    the program in a transient unit. It also runs the renderer whenever it applies a config, and
    hands each granted unit its credentials.

The renderer { data-part="renderer" data-lit="chalkd f-render outputs" }
:   `chalkos-k8s render cluster` reads the node's name and its documents by kind on standard
    input and writes `cluster.json` and `node.json` into `$OUT`. `chalkos-k8s check cluster`
    checks the result. A refusal goes to standard output in the format of chalkos's refusals, so
    chalkctl shows it like one of chalkd's own. `render registry`, `render frr` and `render bfd`
    render the other outputs. The code is in `pkg/kubernetes/render` and
    `pkg/kubernetes/translate`.

Output k8s-cluster { data-part="outputs" data-lit="renderer f-render agent vip units f-inputs" }
:   `/run/chalkos/outputs/k8s-cluster`, with the cluster and the node's Kubernetes settings. The
    preparation, the agent and the VIP election read the cluster here and not from the documents.
    The agent and the VIP election read it only when they start, so the effect `k8s-agent`
    restarts both units when the output changes.

Credentials { data-part="credentials" data-lit="agent vip units f-inputs" }
:   The directory `$CREDENTIALS_DIRECTORY` of a unit. chalkd puts the granted materials there,
    such as `material_ca.cert.pem`. `k8s-prepare`, `k8s-agent` and `k8s-vip` are granted the same
    seven materials, and each gets those its node holds. `k8s-agent` alone also gets the `Addon`
    documents, as `document_Addon.<name>.json`. The hook program gets none, which is why it asks
    the agent.

Oneshot units { data-part="units" data-lit="outputs credentials kubelet containerd" }
:   `k8s-prepare.service` runs `chalkos-k8s prepare` before the kubelet: it writes the kubelet's
    files and, on a control plane, the control plane's certificates and static pods below
    `/run/k8s`. Other units run `controlplane`, `containerd-config`, `registry-mirrors` and
    `registry-credentials`. The kubelet itself runs `chalkos-k8s credential-provider` for a
    private image. The code is in `pkg/kubernetes/node` and `pkg/kubernetes/units`.

chalkos-k8s-hooks { data-part="hooks" data-lit="chalkd f-run f-agent agent f-vip vip f-registry registry" }
:   One program for every hook. chalkd starts it once for each call, writes the request as JSON to
    its standard input and reads the answer from its standard output. The sandbox leaves it root
    without capabilities and with Unix sockets as its only network. Most hooks ask the agent's
    socket, `vip-release` and `vip-resume` ask the socket of `k8s-vip`, and the three registry
    hooks ask the registry's. `plan` asks nobody: it decides from its arguments, in `pkg/rollout`.

k8s-agent { data-part="agent" data-lit="outputs credentials f-inputs f-apiserver apiserver f-etcd etcd f-agent hooks" }
:   `chalkos-k8s agent`, a unit of the type `notify` that restarts on failure. It issues its own
    short-lived client certificates for the API server and for etcd from the materials, and keeps
    them in memory. Its socket has about two dozen endpoints, such as `GET /facts`,
    `POST /bootstrap`, `POST /drain` and `GET /etcd/members`. `k8s-agent.service` is one of the
    image's health units, and the hook `node-health` asks `GET /health` during the health check of
    a boot.

k8s-vip { data-part="vip" data-lit="outputs credentials f-election etcd f-vip hooks" }
:   `chalkos-k8s vip`, the VIP election of a control plane, in a process and a unit of its own.
    The binary is the agent's: `chalkos-k8s agent` starts with `NoVIP` set, and `chalkos-k8s vip`
    runs only the election, which adds the VIPs to an interface while the node holds them. It
    answers two requests on `/run/k8s/vip.sock`, `POST /vip/release` and `POST /vip/resume`. The
    hooks send them around a reboot, and the agent when the node leaves etcd. On a worker, and in
    a cluster without VIPs, it only waits. `k8s-vip.service` is a health unit of the image too.
    [Addresses, the VIP and pod traffic](addresses-the-vip-and-pod-traffic.md) covers the
    election.

k8s-registry { data-part="registry" data-lit="f-registry hooks f-pull containerd" }
:   `chalkos-k8s-registry serve`, on the nodes that serve the cluster registry, as a system user
    of its own. It serves TLS with the node certificate, and a Unix socket for its group at
    `/run/k8s-registry/registry.sock`. The registry hooks run in that group. The deep dive
    [The cluster registry and the air gap](the-cluster-registry-and-the-air-gap.md) covers it.

API server { data-part="apiserver" data-lit="agent f-apiserver kubelet" }
:   A static pod of the control plane. The agent applies objects to the API server of its own
    node, approves certificate requests there, and cordons and drains any Node of the cluster
    through it. This is why a worker's drain runs on a control plane.

etcd { data-part="etcd" data-lit="agent f-etcd vip f-election kubelet f-pods" }
:   A static pod too. The agent asks the node's own member for the members, their health and the
    leader, adds and promotes a member during a join, and keeps the restart reservation of
    [Upgrades behind quorum](upgrades-behind-quorum.md) there. The VIP election is an election in
    etcd.

kubelet { data-part="kubelet" data-lit="f-pods etcd apiserver units" }
:   `kubelet.service`, which runs etcd and the control plane from the manifests in
    `/run/k8s/manifests`. `k8s-prepare` writes them at boot on a bootstrapped control plane. The
    agent writes them during a bootstrap and a join.

containerd { data-part="containerd" data-lit="f-pull registry units" }
:   Runs the containers. It pulls the images of the mirrored hosts from the cluster registry over
    TLS, with the node certificate.

</div>

### One operation, call by call

The steps follow `chalkctl k8s etcd-members` in a cluster of three control planes, `cp1` to
`cp3`. Each step lights what is at work and rewrites the notes of the parts that changed.

<figure class="course-figure" id="fig-operation">
--8<-- "docs/how-it-works/course/figures/programs-on-a-node.svg"
<figcaption>The same figure, lit by one call of chalkctl k8s etcd-members.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-operation" markdown>

1. chalkctl reads the descriptor of the image that the cluster files name. The operation
   `etcd-members` has one step: the hook `etcd-members`, on any node for which `role.coordinator`
   holds.
   { data-lit="chalkctl f-descriptor descriptor" data-text="descriptor-note='operation etcd-members: one step'" }
2. chalkctl evaluates the role for each node from the node's documents in the cluster files. A
   `Node` document of the type `controlplane` makes a coordinator. No node is asked yet. The
   three control planes match, and chalkctl takes them in the order of their names.
   { data-lit="chalkctl descriptor" data-text="chalkctl-note='cp1 first, then cp2 and cp3'" }
3. chalkctl calls the hook on `cp1`, through the node API and with its client certificate. chalkd
   finds `etcd-members` in the image's hook table. The hook needs the role `reader`, which a
   reader client file has.
   { data-lit="chalkctl f-api chalkd" data-text="chalkd-note='etcd-members needs a reader'" }
4. chalkd starts `chalkos-k8s-hooks` in a transient unit and writes the request to its standard
   input. The program picks the handler by the hook's name.
   { data-lit="chalkd f-run hooks" data-text="hooks-note='runs etcd-members'" }
5. The handler asks the agent: `GET /etcd/members` on `/run/k8s/agent.sock`. Its request ends 5
   seconds before the hook's own deadline, so the hook can still answer chalkd.
   { data-lit="hooks f-agent agent" data-text="agent-note='GET /etcd/members'" }
6. The agent checks that the node is an etcd member. It reads the materials from its credentials,
   issues an etcd client certificate from them, and asks the node's own member for the members,
   their health and the leader.
   { data-lit="agent credentials f-inputs f-etcd etcd" data-text="etcd-note='three voters, cp1 leads'" }
7. The agent answers with the members as JSON. The hook makes a row of each and answers `OK`
   with the message `members: 3`. The program writes its answer to standard output and exits,
   and chalkd returns the answer to chalkctl.
   { data-lit="agent f-agent hooks f-run chalkd f-api chalkctl" data-text="agent-note='200, three members' hooks-note='OK, members: 3'" }
8. chalkctl prints the step's line and then the step's output. The descriptor declares it as the
   table `members`, and the columns come from the schema of the hook's facts.
   { data-lit="chalkctl descriptor" data-text="chalkctl-note='prints the table members'" }

</div>

Three things can go wrong on the way, and each ends differently:

- chalkctl cannot reach `cp1`. It prints `not reached` and asks `cp2`. After a hook that writes it
  moves on only if the call was never sent.
- The agent of `cp1` does not answer. The hook answers `RETRY` at once and asks for the next try
  in 5 seconds. chalkctl asks `cp1` again until the operation's `--timeout`, 10 minutes by default.
  An agent that takes the request and does not finish it is cut off after 40 seconds, 5 seconds
  before the hook's deadline, with the same answer.
- The agent refuses, as on a control plane that is no etcd member. It answers 409 with the reason
  `NOT_ETCD_MEMBER`, the hook answers `DENIED`, and the operation ends. An answer from a node
  ends a step, so chalkctl does not try `cp2`.

## Read

Read these sections in this order. They take about 25 minutes. Each one comes with something to
look for.

1. [What a hook is](https://chalkos.dev/build/write-a-hook/#what-a-hook-is), 3 minutes. Look for
   what chalkd does around a write hook that it does not do around a read hook.
2. [The flavor runs as units, an agent and hooks](../overview.md#the-flavor-runs-as-units-an-agent-and-hooks),
   4 minutes. Look for the units that run `chalkos-k8s`, and for why chalkctl needs no code of
   the flavor.
3. [The materials and their grants decide what each unit reads](../overview.md#the-materials-and-their-grants-decide-what-each-unit-reads),
   3 minutes. Look for what restarts a granted unit, and for what the delivery check waits for.
4. [The agent bootstraps the first control plane](../control-plane.md#the-agent-bootstraps-the-first-control-plane),
   4 minutes. Look for what the agent does before it starts anything, and for what the hook adds
   to the agent's answer.
5. [The agent applies the add-ons and the Addon documents](../control-plane.md#the-agent-applies-the-add-ons-and-the-addon-documents)
   and [Addon documents reach the agent alone](../control-plane.md#addon-documents-reach-the-agent-alone),
   4 minutes. Look for the four events that start the control plane's loop, and for the one that
   restarts no unit.
6. [A control plane's agent drains each node](../upgrades.md#a-control-planes-agent-drains-each-node),
   2 minutes. Look for why the drain of a worker runs on another node.
7. [chalkctl k8s operations](../../reference/operations.md), down to the end of
   [kubeconfig](../../reference/operations.md#kubeconfig), and
   [etcd-members](../../reference/operations.md#etcd-members), 5 minutes. Look for the operation
   that reaches no node, and for the operations that take the cluster's run lock.

## In the code

The operation of the steps above is these lines of the descriptor's source:

```nix title="modules/k8s/operations.nix"
--8<-- "modules/k8s/operations.nix:etcd-members"
```

Its hook is one request to the agent:

```go title="pkg/hooks/etcd.go"
--8<-- "pkg/hooks/etcd.go:etcd-members"
```

Most hooks that ask the agent end in `failed`, which makes `DENIED` of a refusal and `RETRY` of
anything else:

```go title="pkg/hooks/etcd.go"
--8<-- "pkg/hooks/etcd.go:failed"
```

The parts of this chapter are in these files:

| Part | File |
| --- | --- |
| The commands of `chalkos-k8s`, and the two that stay | `cmd/chalkos-k8s/main.go`, `cmd/chalkos-k8s/agent.go` |
| The agent's loops | `pkg/agent/kubernetes.go`, `pkg/agent/controlplane.go`, `pkg/agent/join.go` |
| The agent's socket and its client `Ask` | `pkg/agent/socket.go` |
| The hook program and the list of its hooks | `cmd/chalkos-k8s-hooks/main.go`, `pkg/hooks/hooks.go` |
| What a rollout decides, without a cluster | `pkg/rollout` |
| The hooks' roles and sandboxes | `modules/k8s/hooks.nix`, `modules/k8s/registry.nix` |
| The operations | `modules/k8s/operations.nix`, `modules/k8s/registry.nix` |
| The agent's units, grants and effects | `modules/k8s/agent.nix` |
| The registry | `cmd/chalkos-k8s-registry/main.go`, `pkg/registry` |

Each layer is tested with the layer below it replaced:

| Under test | Replaced | By |
| --- | --- | --- |
| A hook, in `pkg/hooks` | the agent | `serveAgent`, an HTTP server on a socket in a temporary directory |
| The hook program | chalkd | `hooktest.Conform` of chalkos, which runs the test binary as the program |
| The agent, in `pkg/agent` | the cluster and the clock | the functions of the struct `Hooks`, the files of `pkg/agent/agenttest`, and virtual time |
| The agent's etcd calls | nothing | etcd members that `pkg/kubernetes/etcd/etcdtest` starts inside the test |
| The VIPs, the node's addresses and the drop of forwarded VXLAN | the host's network | `pkg/netnstest`, which runs the test again as root of a new network namespace |
| The descriptor | the nodes and the hooks | the scenarios of `modules/k8s/sim` |
| The image | nothing | the VM checks of `nix/checks` and the tests of `test/e2e`, with the cluster files of `test/fixtures` |

## Check yourself

Answer each question before you open it.

??? question "A module declares a hook that chalkos-k8s-hooks does not serve. Another image leaves out a hook the program serves. What happens in each case?"

    The first image does not build. The build asks the program to describe its hooks and stops
    with `its program describes no hook called` and the hook's name. The second image builds and
    works. The program serves the hook, but the image's hook table lacks it, so chalkd refuses a
    call of it and no step of the descriptor can name it. An image built with
    `chalkos.k8s.registry.enable = false` is such an image: the program still serves
    `registry-catalog`, and nothing calls it.

??? question "The agent of cp1 is starting again. An operator runs chalkctl status and then chalkctl k8s etcd-members. What does each show for cp1?"

    The status shows `cp1` with the problem
    `kubernetes: unknown: the agent does not answer`. The hook `status` answers `OK` with that
    line, because a status that waits would hide the node. `etcd-members` answers `RETRY` with a
    delay of 5 seconds. chalkctl prints a line `RETRY in 5s` and asks `cp1` again until the agent
    is back. It does not move on to `cp2`, because `cp1` answered. `etcd-health` and `api-servers`
    answer `OK` as the status does, with this node's member or API server reported as down, so
    that a phase which expects the node to be down can tell.

??? question "An operator with a reader client file runs chalkctl k8s etcd-leave. Where does the call stop, and what has the agent seen of it?"

    At chalkd. The hook table gives `etcd-leave` the role `admin`, and chalkd checks the caller's
    role before it starts the program. It answers `hook etcd-leave needs the admin role`. No hook
    program runs and the agent sees nothing. The agent's socket has no roles at all: whoever can
    open it may ask anything, so it is open to root alone, and the roles are enforced one layer
    above it.

??? question "A delivery changes only an Addon document of a bootstrapped control plane. Another changes the Cluster document. Which processes start anew in each case?"

    None in the first case. The effect `k8s-addons` reloads `k8s-agent.service`. systemd first
    loads the unit's credentials again, because the unit sets `RefreshOnReload=credentials`. Then
    the unit's `ExecReload` sends SIGHUP, and the agent starts the control plane's loop again in
    the same process, which reads the new documents. Its socket keeps answering, and `k8s-vip` is
    not touched. In the second case the output `k8s-cluster` changes, and the effect `k8s-agent`
    restarts `k8s-agent.service` and `k8s-vip.service`, because both read the cluster only when
    they start.

??? question "A control plane is a learner in the middle of its join when an operator delivers its materials again. What happens, and what if the agent has crashed instead?"

    The delivery waits. Before a delivery chalkd runs the hook `check-delivery`, which asks the
    agent `GET /busy`. While the join adds and promotes the node's member, the agent names the
    step, and the hook answers `RETRY` with it and a delay of 5 seconds. New materials restart
    `k8s-agent.service`, and a restart at that moment would leave a learner behind. The agent also
    names a step while it recovers etcd for `chalkctl k8s etcd-recover`. If the agent does not
    answer at all, the check answers `OK` and the delivery goes on, so a node whose agent is down
    still takes a delivery.

## Homework

Each exercise stands alone and needs a checkout of chalkos-k8s and Nix. None needs a virtual
machine.

### Observe: call a hook by hand

About 15 minutes. A hook program is an ordinary program, so a shell can stand in for chalkd.
Build it and call three hooks with no agent behind the socket. Write down first which of the
three answer `RETRY`:

```sh
nix develop --command go build -o /tmp/k8s-hooks ./cmd/chalkos-k8s-hooks
req='{"apiVersion":"hook.chalkos.dev/v1","method":"METHOD_RUN","self":"cp1","run":{"hook":"%s"}}'
call() { printf "$req" "$1" | /tmp/k8s-hooks -socket /tmp/no-agent.sock; echo; }
call facts
call status
call etcd-health
```

??? success "What the three hooks answer"

    ```text
    {"run":{"result":"RESULT_RETRY","retryAfter":"5s","message":"the agent does not answer: Get \"http://agent/facts\": dial unix /tmp/no-agent.sock: connect: no such file or directory"}}

    {"run":{"result":"RESULT_OK","facts":{"blocks":[{"line":"kubernetes: unknown: the agent does not answer: Get \"http://agent/status\": dial unix /tmp/no-agent.sock: connect: no such file or directory","problem":true}]}}}

    {"run":{"result":"RESULT_OK","message":"this node's etcd member does not answer: Get \"http://agent/etcd/state\": dial unix /tmp/no-agent.sock: connect: no such file or directory","facts":{"etcd":{"clusterId":"","leader":"","learners":[],"voters":[{"healthy":false,"name":"cp1","unhealthy":"Get \"http://agent/etcd/state\": dial unix /tmp/no-agent.sock: connect: no such file or directory"}]}}}}
    ```

    Only `facts` answers `RETRY`, so its caller asks again. `status` and `etcd-health` answer
    `OK` and report the node as it looks from outside: unknown, and with an etcd member that does
    not answer. `chalkctl status` can then show the node, and a phase that expects this node's
    etcd to be down can recognise it. The request with `"method":"METHOD_DESCRIBE"` and no `run`
    prints what the image's build reads: every hook with its effect, its timeout and the schemas
    of its arguments and facts.

### Read: one test of the agent

About 25 minutes. Read `kubernetesNode` in `pkg/agent/node_test.go`, the struct `Hooks` in
`pkg/agent/kubernetes.go` and `TestControlPlaneLoopRestarts` in `pkg/agent/kubernetes_test.go`.
Then run the test:

```sh
nix develop --command go test ./pkg/agent -run 'TestControlPlaneLoopRestarts$' -v
```

Answer:

1. Where are the test node's cluster file and materials, and what stands in for its cluster?
2. The first run of the loop fails. How long does the agent wait before the second, and how long
   does the test take?
3. Which sentence of this chapter does the test prove?

??? success "Answers"

    ```text
    === RUN   TestControlPlaneLoopRestarts
    2026/12/23 14:23:59 bootstrapped: the control plane starts
    2026/12/23 14:23:59 kubernetes: the control plane's loop stopped: the API server went away; starting it again in 5s
    --- PASS: TestControlPlaneLoopRestarts (0.01s)
    PASS
    ```

    1. In a temporary directory, laid out by `Paths` and written by `WriteNode` of
       `pkg/agent/agenttest`. The functions of `Hooks` stand in for the cluster: `kubernetesNode`
       sets ones that contact nothing, and the test replaces `ControlPlane`, the body of the
       control plane's loop.
    2. 5 seconds, the first backoff of `superviseControlPlane`. The test takes a hundredth of a
       second, because `testwait.Bubble` of chalkos runs it in a bubble whose clock jumps
       whenever every goroutine waits.
    3. That the control plane's loop reads the credentials each time it starts. The first run
       writes other materials and fails, and the second run gets the new CA.

### Change: give chalkctl k8s an operation

About 60 minutes. `chalkctl k8s etcd-members` prints a table. Add `chalkctl k8s etcd-leader`,
which prints one line such as `cp2 leads`. The agent needs no change, because `GET /etcd/members`
already marks the leader.

1. Write the handler `etcdLeader` in `pkg/hooks/etcd.go`. It answers `OK` with the fact `leader`,
   and `RETRY` with `etcd has no leader` while no member leads.
2. Add it to `Handlers` in `pkg/hooks/hooks.go` as the read hook `etcd-leader`.
3. Prove both answers in a test that uses `serveAgent`, and run `go test ./pkg/hooks`.
4. Declare the hook in `modules/k8s/hooks.nix` with the role `reader`, and the operation in
   `modules/k8s/operations.nix` with an output of the type `text`.
5. Build the descriptor and the hook table. This compiles the hook program and builds no image:

    ```sh
    nix build .#nixosConfigurations.k8s-1-37-kvm.config.system.build.chalkosOrchestration
    jq -c '.operations["etcd-leader"]' result/orchestration.json
    ```

Predict what step 5 prints if you skip step 2, and try it.

??? note "Hint for step 1"

    Copy `etcdMembers`. Its answer type is a struct with JSON tags, from which chalkos derives
    the schema of the hook's facts.

??? success "A solution and what the build prints"

    ```go title="pkg/hooks/etcd.go"
    // EtcdLeader is the answer of etcd-leader: the name of the member that leads.
    type EtcdLeader struct {
    	Leader string `json:"leader"`
    }

    // etcdLeader names the member that leads the node's etcd cluster.
    func (h *Hooks) etcdLeader(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[EtcdLeader] {
    	var list []agent.EtcdMember
    	if err := askWithin(ctx, etcdMembersTimeout, h.o.Socket, http.MethodGet, "/etcd/members", nil, &list); err != nil {
    		return failed[EtcdLeader](err)
    	}
    	for _, m := range list {
    		if m.Leader {
    			return hook.OK(EtcdLeader{Leader: m.Name}, "%s leads", m.Name)
    		}
    	}
    	return hook.Retry[EtcdLeader](agentRetry, "etcd has no leader")
    }
    ```

    ```go title="pkg/hooks/hooks.go"
    hook.Read("etcd-leader", h.etcdLeader, hook.Timeout(etcdMembersTimeout), hook.Reasons(agent.Reasons...)),
    ```

    ```go title="pkg/hooks/etcd_test.go"
    func TestEtcdLeader(t *testing.T) {
    	socket := serveAgent(t, map[string]any{"GET /etcd/members": []agent.EtcdMember{
    		{Name: "cp1", ID: "8f3a1c62d0e94b17"},
    		{Name: "cp2", ID: "2d01aa7c5b3e9f04", Leader: true},
    	}})
    	if r := run(t, socket, "etcd-leader"); !ok(r) || r.GetMessage() != "cp2 leads" {
    		t.Errorf("etcd-leader: %v", r)
    	}
    	none := serveAgent(t, map[string]any{"GET /etcd/members": []agent.EtcdMember{{Name: "cp1"}}})
    	if r := run(t, none, "etcd-leader"); r.GetResult() != hookv1.RunResponse_RESULT_RETRY {
    		t.Errorf("etcd-leader without a leader: %v", r)
    	}
    }
    ```

    ```nix title="modules/k8s/hooks.nix"
    etcd-leader = chalkosLib.hook {
      inherit program;
      role = "reader";
    };
    ```

    ```nix title="modules/k8s/operations.nix"
    etcd-leader = chalkosLib.operation {
      help = "Name the member that leads the cluster's etcd";
      steps = [
        (hooks.etcd-leader.on (on.anyOf (cel "role.coordinator")) {
          output = {
            name = "leader";
            type = "text";
          };
        })
      ];
    };
    ```

    The descriptor then holds the operation as chalkctl will read it:

    ```text
    {"help":"Name the member that leads the cluster's etcd","steps":[{"hook":"etcd-leader","on":{"anyOf":"role.coordinator"},"output":{"name":"leader","type":"text"}}]}
    ```

    Without step 2 the program compiles, and the build of the hook table fails:

    ```text
    chalkd: hook etcd-leader: its program describes no hook called etcd-leader (it describes: api-servers, bootstrap, check-delivery, ...
    ```

    No file of chalkctl or chalkd changed. An operator gets the command with the next image,
    because chalkctl reads the operation from it. A change for the repository would also add the
    operation to `docs/reference/operations.md`.

## Next

This chapter ends the course. Two deep dives go further into the flavor:
[The cluster registry and the air gap](the-cluster-registry-and-the-air-gap.md) follows the third
program of this chapter, and [The BGP extension](the-bgp-extension.md) gives an image a kind, an
output and a unit of its own without a change to the flavor.

Two more projects build on what the course taught. [chalkos-router](https://router.chalkos.dev/) is
a second flavor, and [the chalkos controller](https://controller.chalkos.dev/) runs the engine of
chalkctl inside a cluster.
