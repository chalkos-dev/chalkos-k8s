package agent

import (
	"context"
	"fmt"

	"github.com/chalkos-dev/chalkos/pkg/imageref"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
)

// Facts are the facts hook's answer about the node, which a descriptor reads as node.status.k8s.
// Every node has every field; a field that does not apply is empty.
type Facts struct {
	// Kind is controlplane or worker, or "" on a node whose config has no cluster.
	Kind string `json:"kind"`
	// Phase is the node's phase, as in Status.
	Phase string `json:"phase"`
	// NodeReady is the status of the Node's Ready condition (True, False or Unknown), or the reason
	// it is not known, for example because the kubelet has not reported since the node's boot. It is
	// empty before the node joined.
	NodeReady string `json:"nodeReady"`
	// UpgradeCordoned is set while a run holds the node: a run cordoned it, and neither a run nor
	// kubectl uncordon has made it schedulable again.
	UpgradeCordoned bool `json:"upgradeCordoned,omitempty"`
	// Versions are the Kubernetes releases the node runs.
	Versions Versions `json:"versions"`
	// AddonsApplied is set on a bootstrapped control plane once its loop applied the add-ons.
	AddonsApplied bool     `json:"addonsApplied"`
	Etcd          EtcdFact `json:"etcd"`
	VIP           VIPFact  `json:"vip"`
	// ControlPlaneCurrent is set on a bootstrapped control plane while its API server is ready, and
	// its API server and etcd serve the node's current certificates.
	ControlPlaneCurrent bool `json:"controlPlaneCurrent"`
	// ControlPlanePodsCurrent is set on a control plane while its static pods run the images of its
	// config and are Ready.
	ControlPlanePodsCurrent bool `json:"controlPlanePodsCurrent"`
}

// Versions are the releases a node runs, such as 1.37.3. APIServer is the one in the running config
// and is set on every node. ControllerManager and Scheduler are those of a control plane's static
// pods. Kubelet is the image's.
type Versions struct {
	APIServer         string `json:"apiServer"`
	ControllerManager string `json:"controllerManager"`
	Scheduler         string `json:"scheduler"`
	Kubelet           string `json:"kubelet"`
}

// VIPFact is whether the node holds the cluster's VIPs. A node that cannot tell may hold them, so
// it counts as their holder and vip-release runs before its reboot.
type VIPFact struct {
	Holder bool `json:"holder"`
	// Resume is always true and says that the node's image has the hook vip-resume. The facts of an
	// older image lack it, so the descriptor of a newer image does not call the hook there.
	Resume bool `json:"resume"`
}

// EtcdFact is the node's part in etcd: whether it is a member, whether it is a voter or a learner,
// and whether it leads and answers. The cluster's ID is 16 hex digits.
type EtcdFact struct {
	Member    bool   `json:"member"`
	Voter     bool   `json:"voter"`
	Learner   bool   `json:"learner"`
	Leader    bool   `json:"leader"`
	Healthy   bool   `json:"healthy"`
	ClusterID string `json:"clusterId"`
}

// release returns the release in an image reference's tag, such as 1.37.3, or "" without one.
func release(ref string) string {
	r, err := imageref.Parse(ref)
	if err != nil {
		return ""
	}
	v, err := r.Version()
	if err != nil {
		return ""
	}
	return v.Release()
}

// Facts returns the node's current facts. On a control plane that may be an etcd member it asks the
// node's own member for the etcd part, which stays empty when the member does not answer.
func (a *Agent) Facts(ctx context.Context) (Facts, error) {
	k := a.k
	st, err := k.status(ctx)
	if err != nil {
		return Facts{}, err
	}
	f := Facts{Kind: st.Kind, Phase: st.Phase, NodeReady: st.NodeReady, UpgradeCordoned: st.UpgradeCordoned, AddonsApplied: st.AddonsApplied,
		Versions:                Versions{APIServer: st.APIServerVersion, Kubelet: st.KubeletVersion},
		VIP:                     VIPFact{Holder: st.VIP != "" && st.VIP != "standby", Resume: true},
		ControlPlaneCurrent:     st.ControlPlaneCurrent,
		ControlPlanePodsCurrent: st.ControlPlanePodsCurrent,
	}
	for _, p := range st.ControlPlaneStaticPods {
		switch p.Name {
		case "kube-controller-manager":
			f.Versions.ControllerManager = release(p.Image)
		case "kube-scheduler":
			f.Versions.Scheduler = release(p.Image)
		}
	}
	if st.Kind != k8s.KindControlPlane || (st.Phase != PhaseBootstrapped && st.Phase != PhaseJoining) {
		return f, nil
	}
	e, err := k.etcdFact(ctx)
	if err != nil {
		k.hooks.EtcdLogf("the facts' etcd part: %v", err)
		return f, nil
	}
	f.Etcd = e
	return f, nil
}

// etcdFact asks the node's own etcd member what it is.
func (k *side) etcdFact(ctx context.Context) (EtcdFact, error) {
	e, _, err := k.etcdMembers(ctx)
	return e, err
}

// etcdMembers asks the node's own etcd member what it is and which members it lists.
func (k *side) etcdMembers(ctx context.Context) (EtcdFact, []etcd.Member, error) {
	c, err := k.cluster()
	if err != nil {
		return EtcdFact{}, nil, err
	}
	share, err := k.state.ReadSecrets()
	if err != nil {
		return EtcdFact{}, nil, err
	}
	if m, _, err := k.state.ReadMembership(); err != nil || m == knode.MembershipLeft {
		return EtcdFact{}, nil, err
	}
	cli, err := k.dialEtcd(c, share)
	if err != nil {
		return EtcdFact{}, nil, err
	}
	defer cli.Close()
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	local := k.localEtcd(c)
	st, err := cli.Status(ctx, local)
	if err != nil {
		return EtcdFact{}, nil, fmt.Errorf("ask etcd at %s: %w", local, err)
	}
	own, members, err := cli.Local(ctx, local)
	if err != nil {
		return EtcdFact{}, nil, err
	}
	return EtcdFact{
		Member:    true,
		Voter:     !own.Learner,
		Learner:   own.Learner,
		Leader:    st.Leader == st.Header.MemberId,
		Healthy:   len(st.Errors) == 0,
		ClusterID: fmt.Sprintf("%016x", st.Header.ClusterId),
	}, members, nil
}
