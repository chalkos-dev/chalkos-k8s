// Package hooks implements the hooks of the k8s flavor, which the program chalkos-k8s-hooks serves.
// They answer chalkd from the arguments of a call and from what the node's agent reports over its
// socket.
package hooks

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/clusterregistry"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/translate"
	"github.com/chalkos-dev/chalkos-k8s/pkg/rollout"
	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/tool"
)

// Reasons of the hooks' DENIED answers.
const (
	// ReasonMaterialsKind means that the delivered materials do not match the node's type in the
	// Node document.
	ReasonMaterialsKind = "MATERIALS_KIND"
	// ReasonMaterialsNode means that a worker's kubelet certificate is for another node.
	ReasonMaterialsNode = "MATERIALS_NODE"
	// ReasonNeedsRestart means that some pods trust only the old Kubernetes CA until they are
	// restarted.
	ReasonNeedsRestart = "NEEDS_RESTART"
	// ReasonRecreate means that some Secrets contain service-account tokens of the old key until
	// they are recreated.
	ReasonRecreate = "RECREATE"
)

// busyRetry is how long a delivery waits before it asks again while the agent is busy.
const busyRetry = 5 * time.Second

// Options are the sockets and programs the hooks use.
type Options struct {
	// Socket is the agent's socket. The default is agent.Socket.
	Socket string
	// VIPSocket is the socket of chalkos-k8s vip. The default is agent.VIPSocket.
	VIPSocket string
	// RegistrySocket is the cluster registry's socket. The default is clusterregistry.Socket.
	RegistrySocket string
	// RegistryEnv is the environment file of the cluster registry's unit, which exists on a node
	// that serves the registry. The default is clusterregistry.EnvFile.
	RegistryEnv string
	// Vtysh is the path of FRR's vtysh, which the status uses to read the BGP sessions while the
	// file Speaker exists. It is empty on an image without FRR.
	Vtysh, Speaker string
	// Run runs vtysh. The default is tool.ExecRunner.
	Run tool.Runner
}

// Hooks are the k8s flavor's hooks.
type Hooks struct{ o Options }

// New returns the hooks with the options o.
func New(o Options) *Hooks {
	o.Socket = cmp.Or(o.Socket, agent.Socket)
	o.VIPSocket = cmp.Or(o.VIPSocket, agent.VIPSocket)
	o.RegistrySocket = cmp.Or(o.RegistrySocket, clusterregistry.Socket)
	o.RegistryEnv = cmp.Or(o.RegistryEnv, clusterregistry.EnvFile)
	if o.Run == nil {
		o.Run = tool.ExecRunner{}
	}
	return &Hooks{o: o}
}

// Handlers returns the hooks that chalkos-k8s-hooks serves.
func (h *Hooks) Handlers() []hook.Handler {
	return []hook.Handler{
		hook.DeliveryCheck("check-delivery", h.checkDelivery, hook.Reasons(ReasonMaterialsKind, ReasonMaterialsNode)),
		hook.Read("facts", h.facts),
		hook.Read("node-health", h.nodeHealth),
		hook.Write("bootstrap", h.bootstrap, hook.Timeout(bootstrapTimeout)),
		hook.Read("status", h.status, hook.Timeout(statusTimeout)),
		hook.Read("etcd-members", h.etcdMembers, hook.Timeout(etcdMembersTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("etcd-leave", h.etcdLeave, hook.Timeout(leaveTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("etcd-remove-member", h.etcdRemoveMember, hook.Timeout(removeTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("etcd-recover", h.etcdRecover, hook.Timeout(recoverTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("etcd-restart-lock", h.etcdRestartLock, hook.Timeout(etcdMembersTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("etcd-restart-unlock", h.etcdRestartUnlock, hook.Timeout(etcdMembersTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("plan", h.plan, hook.Reasons(rollout.PlanReasons...)),
		hook.Read("etcd-quorum", h.etcdQuorum, hook.Timeout(etcdStateTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("etcd-health", h.etcdHealth, hook.Timeout(etcdStateTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("api-servers", h.apiServers, hook.Timeout(apiTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("node-ready", h.nodeReady, hook.Timeout(statusTimeout)),
		hook.Read("components-current", h.componentsCurrent, hook.Timeout(statusTimeout+apiTimeout)),
		hook.Write("drain", h.drain, hook.Timeout(drainTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("uncordon", h.uncordon, hook.Timeout(apiTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("etcd-move-leader", h.etcdMoveLeader, hook.Timeout(apiTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("etcd-restart-reserve", h.etcdRestartReserve, hook.Timeout(etcdStateTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("etcd-restart-release", h.etcdRestartRelease, hook.Timeout(etcdStateTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("vip-release", h.vipRelease, hook.Timeout(vipReleaseTimeout)),
		hook.Write("vip-resume", h.vipResume, hook.Timeout(vipResumeTimeout)),
		hook.Write("revoke", h.revoke, hook.Timeout(apiTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("renew-kubelet-serving", h.renewKubeletServing, hook.Timeout(restartTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("restart-addons", h.restartAddons, hook.Timeout(restartTimeout), hook.Reasons(agent.Reasons...)),
		hook.Write("reencrypt-secrets", h.reencryptSecrets, hook.Timeout(reencryptTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("token-secrets", h.tokenSecrets, hook.Timeout(apiTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("encrypted-current", h.encryptedCurrent, hook.Timeout(etcdStateTimeout), hook.Reasons(agent.Reasons...)),
		hook.Read("pods-trust-ca", h.podsTrustCA, hook.Timeout(apiTimeout), hook.Reasons(append([]string{ReasonNeedsRestart}, agent.Reasons...)...)),
		hook.Read("tokens-current", h.tokensCurrent, hook.Timeout(apiTimeout), hook.Reasons(append([]string{ReasonRecreate}, agent.Reasons...)...)),
		hook.Read("registry-catalog", h.registryCatalog, hook.Timeout(registryTimeout), hook.Reasons(ReasonCatalogLimit)),
		hook.Write("registry-delete", h.registryDelete, hook.Timeout(registryTimeout), hook.Reasons(ReasonBadImage)),
		hook.Write("registry-gc", h.registryCollect, hook.Timeout(collectTimeout)),
	}
}

// agentRetry is how long a hook waits before it asks an agent that did not answer again.
const agentRetry = 5 * time.Second

// bootstrapTimeout limits a bootstrap: starting etcd and the control plane, and applying the
// add-ons.
const bootstrapTimeout = 10 * time.Minute

// facts returns the node's facts, which the descriptor reads as node.status.k8s.
func (h *Hooks) facts(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[agent.Facts] {
	var f agent.Facts
	if err := agent.Ask(ctx, h.o.Socket, http.MethodGet, "/facts", nil, &f); err != nil {
		return hook.Retry[agent.Facts](agentRetry, "the agent does not answer: %v", err)
	}
	return hook.OK(f, "%s", f.Phase)
}

// nodeHealth is part of the boot's health check. It answers OK if the agent finds the node's part
// in its cluster healthy, or leaves the decision to the other checks of the boot. It answers RETRY
// while the node is not healthy yet or the agent does not answer.
func (h *Hooks) nodeHealth(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[hook.None] {
	var a agent.HealthAnswer
	if err := agent.Ask(ctx, h.o.Socket, http.MethodGet, "/health", nil, &a); err != nil {
		return hook.Retry[hook.None](agentRetry, "the agent does not answer: %v", err)
	}
	if a.Problem != "" {
		return hook.Retry[hook.None](agentRetry, "%s", a.Problem)
	}
	return hook.OK(hook.None{}, "")
}

// bootstrap initialises the cluster on this control plane and waits until it has applied the
// add-ons. A node that is already an etcd member gives the same answer.
//
// It answers RETRY until the Node is Ready and the control-plane pods are Ready and run what the
// config names. The nodes that join next, and the delivery after the joins, then find a healthy
// cluster. A node that cannot bootstrap yet, for example because its preparation has not finished,
// also answers RETRY.
//
// The facts contain the etcd cluster's ID, which chalkctl records as the cluster's.
func (h *Hooks) bootstrap(ctx context.Context, _ hook.Call, _ hook.None) hook.Result[agent.BootstrapAnswer] {
	var b agent.BootstrapAnswer
	if err := agent.Ask(ctx, h.o.Socket, http.MethodPost, "/bootstrap", nil, &b); err != nil {
		return hook.Retry[agent.BootstrapAnswer](agentRetry, "%v", err)
	}
	var s agent.StatusAnswer
	if err := agent.Ask(ctx, h.o.Socket, http.MethodGet, "/status", nil, &s); err != nil {
		return hook.Retry[agent.BootstrapAnswer](agentRetry, "the bootstrapped node's status: %v", err)
	}
	if why := controlPlaneNotReady(s); why != "" {
		return hook.Retry[agent.BootstrapAnswer](agentRetry, "etcd cluster %s; %s", b.ClusterID, why)
	}
	if b.Already {
		return hook.OK(b, "bootstrapped already: etcd cluster %s", b.ClusterID)
	}
	return hook.OK(b, "etcd cluster %s; applied %d objects", b.ClusterID, b.Applied)
}

// controlPlaneNotReady explains why a control plane is not healthy yet: its Node is not Ready, or
// its control-plane pods are not Ready or do not match its config. It returns "" for a healthy one.
func controlPlaneNotReady(s agent.StatusAnswer) string {
	switch {
	case s.NodeReady != "True":
		return "its Node is not Ready yet: " + cmp.Or(s.NodeReady, "unregistered")
	case !s.ControlPlanePodsCurrent:
		return "its control plane is not ready yet: " + s.ControlPlanePods
	}
	return ""
}

// checkDelivery checks a delivery before it changes the node. It refuses materials that do not
// match the node's type in the delivered config, and a worker's kubelet certificate for another
// node. An install is not checked, because it carries no materials.
//
// It answers RETRY while the agent adds the node's etcd member or recovers etcd, because the delivery
// could restart the agent and interrupt that. If the agent does not answer, as on a node without a cluster, the
// delivery goes on.
func (h *Hooks) checkDelivery(ctx context.Context, c hook.Call, d hook.Delivery) hook.Result[hook.DeliveryFacts] {
	if d.Materials != nil && d.Phase != hook.PhaseInstall {
		config := d.Config
		if config == nil {
			config = d.Running
		}
		if want := nodeType(config); want != "" {
			got := materialsKind(d.Materials)
			if got != want {
				return hook.Denied[hook.DeliveryFacts](ReasonMaterialsKind, "the materials are a %s's, but the node's Node document gives it the type %s", kindName(got), want)
			}
			if node := kubeletNode(d.Materials); got == kubernetes.KindWorker && node != "" && node != c.Self {
				return hook.Denied[hook.DeliveryFacts](ReasonMaterialsNode, "the kubelet certificate of the materials is for node %s, not %s", node, c.Self)
			}
		}
	}
	if busy, err := agent.AskBusy(ctx, h.o.Socket); err == nil && busy != "" {
		return hook.Retry[hook.DeliveryFacts](busyRetry, "%s", busy)
	}
	return hook.OK(hook.DeliveryFacts{}, "")
}

// nodeType returns the node's type from the config's Node document, or "" without one.
func nodeType(c *hook.DeliveryConfig) string {
	if c == nil {
		return ""
	}
	for _, d := range c.Documents {
		if d["apiVersion"] == translate.API && d["kind"] == "Node" {
			spec, _ := d["spec"].(map[string]any)
			t, _ := spec["type"].(string)
			return t
		}
	}
	return ""
}

// materialsKind returns the type of node the materials are for. Only a control plane's materials
// include the key of the Kubernetes CA.
func materialsKind(m *hook.DeliveryMaterials) string {
	if ca, ok := m.Items[kpki.MaterialCA]; ok && ca.WithKey {
		return kubernetes.KindControlPlane
	}
	return kubernetes.KindWorker
}

// kubeletNode returns the node a worker's kubelet certificate is for, or "" without a certificate.
func kubeletNode(m *hook.DeliveryMaterials) string {
	leaf, ok := m.Items[kpki.MaterialKubeletClient]
	if !ok {
		return ""
	}
	block, _ := pem.Decode([]byte(leaf.Certificate))
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(cert.Subject.CommonName, kpki.NodeUserPrefix)
}

// kindName returns the words for a type of node in a message.
func kindName(kind string) string {
	if kind == kubernetes.KindControlPlane {
		return "control plane"
	}
	return kind
}
