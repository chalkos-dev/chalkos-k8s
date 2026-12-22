package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/revoked"
)

// revokeLab is a bootstrapped control plane with a fake API server that has the Nodes of w1 and w7.
type revokeLab struct {
	s  *testNode
	cs *fake.Clientset
}

func newRevokeLab(t *testing.T) *revokeLab {
	t.Helper()
	s := kubernetesNode(t, k8s.KindControlPlane, true)
	write(t, s.k.state.BootstrappedMarker(), "")
	l := &revokeLab{s: s, cs: fake.NewClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w7"}},
	)}
	s.k.hooks.APIClient = func(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error) { return l.cs, nil }
	return l
}

func (l *revokeLab) list(t *testing.T) revoked.List {
	t.Helper()
	list, err := revoked.Load(context.Background(), l.cs)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// policyNames returns the list of retired names in the applied admission policy.
func (l *revokeLab) policyNames(t *testing.T) string {
	t.Helper()
	p, err := l.cs.AdmissionregistrationV1().ValidatingAdmissionPolicies().Get(context.Background(), revoked.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return p.Spec.Variables[0].Expression
}

// Retire adds a name to the ConfigMap, applies the admission policy with it and deletes its Node. A
// second call changes nothing. An invalid name is refused.
func TestRetire(t *testing.T) {
	l := newRevokeLab(t)
	a := agentOf(l.s)
	ctx := context.Background()
	if r, err := a.Retire(ctx, "w7"); err != nil || !r.Added || !r.NodeDeleted {
		t.Fatalf("retiring w7: %+v, %v", r, err)
	}
	cm, err := l.cs.CoreV1().ConfigMaps(revoked.Namespace).Get(ctx, revoked.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := cm.Data[revoked.Key]; got != `{"names":["w7"]}` {
		t.Errorf("the ConfigMap holds %q", got)
	}
	if got := l.policyNames(t); got != `["w7"]` {
		t.Errorf("the policy names %s", got)
	}
	if _, err := l.cs.CoreV1().Nodes().Get(ctx, "w7", metav1.GetOptions{}); err == nil {
		t.Error("w7's Node is still there")
	}
	version := cm.ResourceVersion
	if r, err := a.Retire(ctx, "w7"); err != nil || r.Added || r.NodeDeleted {
		t.Errorf("retiring w7 again: %+v, %v", r, err)
	}
	if cm, _ := l.cs.CoreV1().ConfigMaps(revoked.Namespace).Get(ctx, revoked.Name, metav1.GetOptions{}); cm.ResourceVersion != version {
		t.Error("retiring w7 again wrote the list")
	}
	for _, name := range []string{"", "W1", "w_1", "w1/x"} {
		if _, err := a.Retire(ctx, name); !refused(err, ReasonNoNode) {
			t.Errorf("retiring %q: %v", name, err)
		}
	}
}

// Retire is refused on a worker and on a control plane that was never bootstrapped, because neither
// keeps the list.
func TestRetireOnControlPlanesOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		s      *testNode
		reason string
	}{
		"a worker":                        {kubernetesNode(t, k8s.KindWorker, true), ReasonNotControlPlane},
		"an unbootstrapped control plane": {kubernetesNode(t, k8s.KindControlPlane, true), ReasonNotEtcdMember},
	} {
		if _, err := agentOf(tc.s).Retire(context.Background(), "w1"); !refused(err, tc.reason) {
			t.Errorf("%s: %v, want %s", name, err, tc.reason)
		}
	}
}

// When applying the policy fails, the retirement fails but the name stays listed. The hook asks
// again, and the next call applies the policy.
func TestRetireRepairs(t *testing.T) {
	l := newRevokeLab(t)
	failing := true
	l.cs.PrependReactor("patch", "validatingadmissionpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failing {
			return true, nil, errors.New("connection reset")
		}
		return false, nil, nil
	})
	a := agentOf(l.s)
	_, err := a.Retire(context.Background(), "w7")
	if _, ok := errors.AsType[*Refusal](err); ok || err == nil || !strings.Contains(err.Error(), "connection reset") || !strings.Contains(err.Error(), "w7 is listed") {
		t.Errorf("with the policy failing: %v", err)
	}
	if !l.list(t).Has("w7") {
		t.Error("w7 is not listed")
	}
	failing = false
	if r, err := a.Retire(context.Background(), "w7"); err != nil || r.Added || !r.NodeDeleted {
		t.Errorf("again: %+v, %v", r, err)
	}
	if got := l.policyNames(t); got != `["w7"]` {
		t.Errorf("the policy names %s", got)
	}
}

// A name that would make the admission policy's list too long for the API server is refused before
// it is listed. A name that is already listed can be retired again.
func TestRetireRefusesPastThePolicysLimit(t *testing.T) {
	l := newRevokeLab(t)
	var names revoked.List
	for i := 0; revoked.LiteralLength(names) <= revoked.MaxLiteralLength-200; i++ {
		names = append(names, fmt.Sprintf("node-%05d-%s", i, strings.Repeat("x", 40)))
	}
	if _, err := l.cs.CoreV1().ConfigMaps(revoked.Namespace).Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: revoked.Namespace, Name: revoked.Name},
		Data:       map[string]string{revoked.Key: `{"names":["` + strings.Join(names, `","`) + `"]}`},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	a := agentOf(l.s)
	// A name of 246 characters, which uses up the remaining room by itself.
	long := "w1." + strings.Repeat(strings.Repeat("x", 59)+".", 4) + "end"
	if _, err := a.Retire(context.Background(), long); !refused(err, ReasonRevokedListFull) || !strings.Contains(err.Error(), fmt.Sprintf("past the %d chalkos-k8s allows", revoked.MaxLiteralLength)) {
		t.Errorf("retiring the long name: %v", err)
	}
	if l.list(t).Has(long) {
		t.Error("the refusal listed the long name")
	}
	if _, err := a.Retire(context.Background(), "w1"); err != nil {
		t.Errorf("retiring a short name within the limit: %v", err)
	}
	if _, err := a.Retire(context.Background(), names[0]); err != nil {
		t.Errorf("retiring %s again: %v", names[0], err)
	}
}

// A bootstrapped control plane's report lists the retired names. If they cannot be read, it gives
// the reason and does not fail. A worker's report lists none.
func TestReportListsRetiredNames(t *testing.T) {
	l := newRevokeLab(t)
	for _, name := range []string{"w7", "w1"} {
		if _, err := revoked.Add(context.Background(), l.cs, name, nil); err != nil {
			t.Fatal(err)
		}
	}
	// No etcd answers here, and the etcd part of the report waits out this timeout.
	l.s.k.timing.EtcdTimeout = 100 * time.Millisecond
	a := agentOf(l.s)
	r, err := a.Report(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Retired == nil || strings.Join(r.Retired.Names, ",") != "w1,w7" || r.Retired.Capacity != revoked.MaxLiteralLength || r.RetiredError != "" {
		t.Errorf("retired %+v, error %q; want w1 and w7", r.Retired, r.RetiredError)
	}
	l.s.k.hooks.APIClient = func(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error) {
		return nil, errors.New("connection refused")
	}
	if r, err = a.Report(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.Retired != nil || !strings.Contains(r.RetiredError, "connection refused") {
		t.Errorf("without the API server: retired %+v, error %q", r.Retired, r.RetiredError)
	}
	worker := kubernetesNode(t, k8s.KindWorker, true)
	if r, err := agentOf(worker).Report(context.Background()); err != nil || r.Retired != nil || r.RetiredError != "" {
		t.Errorf("a worker's report: %+v, %v", r, err)
	}
}
