package agent

import (
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// withAPI makes the node reach a fake API server holding the objects.
func withAPI(s *testNode, objects ...runtime.Object) *fake.Clientset {
	client := fake.NewClientset(objects...)
	s.k.hooks.APIClient = func(k8s.Cluster, kpki.Secrets) (kubernetes.Interface, error) { return client, nil }
	s.k.timing.Poll = 10 * time.Millisecond
	return client
}
