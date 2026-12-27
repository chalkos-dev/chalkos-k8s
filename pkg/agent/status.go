package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// preparation is the progress of preparing the node's Kubernetes files.
type preparation struct {
	// failure is why the last preparation failed, or "" if it did not.
	failure string
	// done is set once a preparation succeeded.
	done bool
}

// readPreparation reads the progress of preparing the node's Kubernetes files.
func readPreparation(s knode.State) (preparation, error) {
	reason, err := s.PreparationError()
	if err != nil || reason != "" {
		return preparation{failure: reason}, err
	}
	done, err := s.Prepared()
	return preparation{done: done}, err
}

// problem says why the node's Kubernetes files cannot be used yet, or returns "" once they can.
func (p preparation) problem() string {
	switch {
	case p.failure != "":
		return "preparation failed: " + p.failure
	case !p.done:
		return "preparing"
	}
	return ""
}

// statusTimeout bounds the status's reads of the Node and its pods from the API server, all
// together.
const statusTimeout = 5 * time.Second

// The phases in Status.
const (
	PhaseNoCluster         = "no-cluster"
	PhasePreparing         = "preparing"
	PhasePreparationFailed = "preparation-failed"
	PhaseWaiting           = "waiting"
	PhaseJoining           = "joining"
	PhaseJoined            = "joined"
	PhaseBootstrapped      = "bootstrapped"
	PhaseLeft              = "left"
	PhaseEtcdDataMissing   = "etcd-data-missing"
)

// Status is the node's Kubernetes side as the agent sees it. State describes the phase in words.
// ReadyDaemonSets are the DaemonSets, as namespace/name, whose pod on the node is Ready and runs in
// this boot.
// PodsNotRunning are the pods bound to the node that do not run.
type Status struct {
	Kind                    string             `json:"kind,omitempty"`
	Phase                   string             `json:"phase"`
	State                   string             `json:"state"`
	APIServerVersion        string             `json:"apiServerVersion,omitempty"`
	KubeletVersion          string             `json:"kubeletVersion,omitempty"`
	AddonsApplied           bool               `json:"addonsApplied"`
	VIP                     string             `json:"vip,omitempty"`
	ControlPlane            string             `json:"controlPlane,omitempty"`
	ControlPlaneCurrent     bool               `json:"controlPlaneCurrent"`
	ControlPlanePods        string             `json:"controlPlanePods,omitempty"`
	ControlPlanePodsCurrent bool               `json:"controlPlanePodsCurrent"`
	ControlPlaneStaticPods  []*ControlPlanePod `json:"controlPlaneStaticPods,omitempty"`
	NodeReady               string             `json:"nodeReady,omitempty"`
	NodeReadyReason         string             `json:"nodeReadyReason,omitempty"`
	NodeReadyMessage        string             `json:"nodeReadyMessage,omitempty"`
	UpgradeCordoned         bool               `json:"upgradeCordoned,omitempty"`
	ReadyDaemonSets         []string           `json:"readyDaemonSets,omitempty"`
	PodsError               string             `json:"podsError,omitempty"`
	PodsNotRunning          []*NodePod         `json:"podsNotRunning,omitempty"`
	PodsNotRunningTotal     int                `json:"podsNotRunningTotal"`
}

// status describes the node's Kubernetes state.
func (k *side) status(ctx context.Context) (*Status, error) {
	c, err := k.cluster()
	switch {
	case errors.Is(err, errNoCluster):
		return &Status{Phase: PhaseNoCluster, State: "no cluster: the node's config gives none for this image"}, nil
	case err != nil:
		return nil, err
	}
	st := &Status{Kind: c.Kind, Phase: PhasePreparing, APIServerVersion: c.APIServerVersion, KubeletVersion: c.Version}
	if _, err := k.state.ReadSecrets(); errors.Is(err, knode.ErrNoMaterials) {
		st.State = "no materials"
		return st, nil
	}
	if prep, err := readPreparation(k.state); err != nil {
		return nil, err
	} else if problem := prep.problem(); problem != "" {
		st.State = problem
		if prep.failure != "" {
			st.Phase = PhasePreparationFailed
		}
		return st, nil
	}
	m, leftovers, err := k.state.ReadMembership()
	if err != nil {
		return nil, err
	}
	// share is set only on a bootstrapped control plane, which can reach its own API server.
	var share *kpki.Secrets
	switch {
	case c.Kind == k8s.KindWorker:
		st.State, st.Phase = "joined", PhaseJoined
	case m == knode.MembershipLeft:
		st.State, st.Phase = "left etcd; reinstall the node to join the cluster again", PhaseLeft
		return st, nil
	case m == knode.MembershipBootstrapped && leftovers.EtcdDataMissing:
		st.State, st.Phase = "etcd data missing: restore etcd or reinstall the node", PhaseEtcdDataMissing
		return st, nil
	case m == knode.MembershipBootstrapped:
		st.State, st.Phase = "bootstrapped", PhaseBootstrapped
		k.mu.Lock()
		if k.split != "" {
			st.State += ": " + k.split
		}
		if step := k.recoveryStepLocked(); step != "" {
			st.State += ": recovering etcd: " + step
		}
		st.AddonsApplied = k.appliedLocked()
		k.mu.Unlock()
		if len(c.VIP.Addresses) > 0 {
			st.VIP = k.vipState(c)
		}
		if s, err := k.state.ReadSecrets(); err == nil {
			share = &s
			st.ControlPlane, st.ControlPlaneCurrent = controlPlaneCurrent, true
			if err := k.hooks.CheckControlPlane(ctx, c, s); err != nil {
				st.ControlPlane, st.ControlPlaneCurrent = err.Error(), false
			}
		}
	default:
		st.State = k.joinStatus(c, m == knode.MembershipJoining)
		st.Phase = PhaseWaiting
		if m == knode.MembershipJoining {
			st.Phase = PhaseJoining
		}
		return st, nil
	}
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	node, err := k.hooks.Node(ctx)
	if err != nil {
		st.NodeReady = fmt.Sprintf("unknown: %v", err)
		return st, nil
	}
	st.NodeReady, st.NodeReadyReason, st.NodeReadyMessage = k.nodeReady(node)
	// kubectl uncordon keeps the mark, so the mark alone does not mean that the node is cordoned.
	_, marked := node.Annotations[upgradeCordon]
	st.UpgradeCordoned = marked && node.Spec.Unschedulable
	if pods, err := k.hooks.Pods(ctx, node.Name); err != nil {
		st.PodsError = err.Error()
	} else {
		list, total := podsNotRunning(pods)
		st.PodsNotRunning, st.PodsNotRunningTotal = list, total
		st.ReadyDaemonSets = k.readyDaemonSets(pods)
	}
	if share != nil {
		if cs, err := k.hooks.APIClient(c, *share); err != nil {
			st.ControlPlanePods = "its static pods are unknown: " + err.Error()
		} else {
			st.ControlPlaneStaticPods, st.ControlPlanePods = controlPlanePods(ctx, cs, c, node.Name)
		}
		st.ControlPlanePodsCurrent = st.ControlPlanePods == controlPlaneCurrent
	}
	if c.Kind == k8s.KindWorker {
		if problem := missingPodRanges(c, node); problem != "" {
			st.State += ": " + problem
		}
	}
	return st, nil
}

// controlPlaneCurrent is the status value for a healthy control plane. ControlPlane has it once
// checkControlPlane passes, and ControlPlanePods once the static pods run the images of the running
// config and are Ready.
const controlPlaneCurrent = "current"

// checkControlPlane checks that the control plane runs on its current files:
// - the API server and etcd present the certificates in these files
// - the API server is ready
// - all static pods are on disk and rendered from these files
// - each static pod's mirror pod is Ready and has the flags and the hash of the PKI files in its manifest
//
// After the files are replaced, the pods run on the old ones until the kubelet restarts them. The
// certificates alone do not always show this: an API server with an outdated encryption config
// serves the same certificates.
func (k *side) checkControlPlane(ctx context.Context, c k8s.Cluster, share kpki.Secrets) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, server := range []struct{ name, url, file string }{
		{"the API server", c.LocalAPIServer(), kpki.FileAPIServer},
		{"etcd", k.localEtcd(c), kpki.FileEtcdServer},
	} {
		u, err := url.Parse(server.url)
		if err != nil {
			return fmt.Errorf("%s: %v", server.name, err)
		}
		if err := servesFile(ctx, u.Host, filepath.Join(k.state.PKI, server.file)); err != nil {
			return fmt.Errorf("%s %v", server.name, err)
		}
	}
	if !k.hooks.APIServerReady(ctx, c, share) {
		return errors.New("the API server is not ready")
	}
	if stale, err := k.state.StaticPodsStale(); err != nil {
		return err
	} else if stale {
		return errors.New("its static pods are not rendered from its files yet")
	}
	want, err := k.state.StaticPods()
	if err != nil {
		return err
	}
	n, err := k8s.ReadNode(k.state.NodeFile)
	if err != nil {
		return err
	}
	cs, err := k.hooks.APIClient(c, share)
	if err != nil {
		return fmt.Errorf("its static pods are unknown: %w", err)
	}
	return staticPodsOnFiles(ctx, cs, n.Name, want)
}

// servesFile checks that the TLS server at addr presents the certificate in the file.
func servesFile(ctx context.Context, addr, file string) error {
	want, err := readCertificate(file)
	if err != nil {
		return fmt.Errorf("has no certificate: %v", err)
	}
	return servesCertificate(ctx, addr, want)
}

// readCertificate reads the certificate in the file.
func readCertificate(file string) (*x509.Certificate, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return pki.ParseCertificate(data)
}

// servesCertificate checks that the TLS server at addr presents want. Skipping the verification is
// safe here: the certificate is only compared with want, and nothing is sent.
func servesCertificate(ctx context.Context, addr string, want *x509.Certificate) error {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("does not answer: %v", err)
	}
	defer conn.Close()
	if got := conn.(*tls.Conn).ConnectionState().PeerCertificates; len(got) == 0 || !got[0].Equal(want) {
		return errors.New("serves certificates the node replaced")
	}
	return nil
}

// kubeletClient returns an API server client with the kubelet's credentials, which may read the
// node's own Node and the pods bound to it.
func (k *side) kubeletClient() (kubernetes.Interface, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", k.state.Kubeconfig())
	if err != nil {
		return nil, err
	}
	cfg.Timeout = 5 * time.Second
	return kubernetes.NewForConfig(cfg)
}

// node reads the node's Node object with the kubelet's credentials.
func (k *side) node(ctx context.Context) (*corev1.Node, error) {
	n, err := k8s.ReadNode(k.state.NodeFile)
	if err != nil {
		return nil, err
	}
	client, err := k.kubeletClient()
	if err != nil {
		return nil, err
	}
	return client.CoreV1().Nodes().Get(ctx, n.Name, metav1.GetOptions{})
}

// pods lists the pods bound to the node with the kubelet's credentials. The list comes from the API
// server's watch cache.
func (k *side) pods(ctx context.Context, node string) ([]corev1.Pod, error) {
	client, err := k.kubeletClient()
	if err != nil {
		return nil, err
	}
	list, err := client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector:   fields.OneTermEqualSelector("spec.nodeName", node).String(),
		ResourceVersion: "0",
	})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// bootIDFile is the kernel's ID of the running boot.
const bootIDFile = "/proc/sys/kernel/random/boot_id"

// nodeReady returns the status, the reason and the message of the Node's Ready condition. After a
// reboot, the API shows the condition from before it until the kubelet reports again. The kubelet
// sends the boot's ID in the same patch as the condition, so a Node with another ID has the old
// condition. Unlike a comparison of times, this needs no correct clock. A container node has the
// boot ID of its host, so there the old condition still counts after a restart.
func (k *side) nodeReady(node *corev1.Node) (status, reason, message string) {
	bootID, err := os.ReadFile(k.o.BootIDFile)
	switch {
	case err != nil:
		return fmt.Sprintf("unknown: read the boot's ID: %v", err), "", ""
	case node.Status.NodeInfo.BootID != strings.TrimSpace(string(bootID)):
		return "unknown: the kubelet has not reported since the node booted", "", ""
	}
	for _, cond := range node.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			return string(cond.Status), cond.Reason, cond.Message
		}
	}
	return string(corev1.ConditionUnknown), "", ""
}

// missingPodRanges says for which of the cluster's address families the Node has no pod range. It
// reports nothing until the controller-manager has allocated a range. The controller-manager
// allocates only the families that the control plane runs with, and a worker's image cannot change
// these.
func missingPodRanges(c k8s.Cluster, node *corev1.Node) string {
	if len(node.Spec.PodCIDRs) == 0 {
		return ""
	}
	families := c.Families()
	have := map[nodeip.Family]bool{}
	for _, cidr := range node.Spec.PodCIDRs {
		if p, err := netip.ParsePrefix(cidr); err == nil {
			have[nodeip.FamilyOf(p.Addr())] = true
		}
	}
	var missing []string
	for _, f := range families {
		if !have[f] {
			missing = append(missing, string(f))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("the Node has no %s pod range; the control plane allocates ranges of the families the cluster was created with", strings.Join(missing, " or "))
}
