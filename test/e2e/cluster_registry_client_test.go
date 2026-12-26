package e2e

import (
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/lab/labtest"
	"github.com/chalkos-dev/chalkos/pkg/pki"
)

// clientRegistryHost is cp1's cluster registry at its IPv6 address, which the ClusterRegistry does
// not name. The lab's documents have a Registry with ca and clientCertificate for it.
const clientRegistryHost = "[fd00:100::11]:5000"

// registryClientCertificate runs a pod on w1 whose image containerd pulls from clientRegistryHost.
// k8s-registry-mirrors.service writes the hosts.toml for it in its sandbox, and containerd finds it
// through the image's own config. The VM check registry covers neither: it runs the unit's program
// directly and configures containerd itself.
//
// The pushed image stays for registryAfterRenewals.
func (c *kubernetesCluster) registryClientCertificate(t *testing.T) {
	c.pushToClusterRegistry(t)
	c.pullWithClientCertificate(t)
}

// registryAfterRenewals pulls the image of registryClientCertificate again after the node
// certificates of cp1 and w1 were renewed. The registry then serves its new certificate, and
// containerd has w1's new one.
func (c *kubernetesCluster) registryAfterRenewals(t *testing.T) {
	c.pullWithClientCertificate(t)
}

// pullWithClientCertificate runs a pod on w1 with the cluster registry's image from
// clientRegistryHost and deletes it again. The pod reports the certificate that containerd presents
// to the registry, which must be the one that w1's chalkd serves now. Without this comparison, a
// pull after a renewal would prove little, because the registry accepts the old certificate until
// it expires.
func (c *kubernetesCluster) pullWithClientCertificate(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	pods := c.cs.CoreV1().Pods("default")
	pod, err := pods.Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "client-certificate-"},
		Spec: corev1.PodSpec{
			NodeSelector:  map[string]string{"kubernetes.io/hostname": "w1"},
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{
				Name:  "busybox",
				Image: clientRegistryHost + "/" + clusterRegistryImage,
				// containerd asks the registry each time, also if w1 has the image from an
				// earlier pull.
				ImagePullPolicy: corev1.PullAlways,
				// The file has the certificate first, then the node issuer's and the key. The
				// pod's status shows what the container writes to /dev/termination-log.
				Command:      []string{"sh", "-c", "sed '/END CERTIFICATE/q' /client.pem > /dev/termination-log"},
				VolumeMounts: []corev1.VolumeMount{{Name: "client", MountPath: "/client.pem", ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{{Name: "client", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{
				Path: "/run/containerd/certs.d/k8s-registry-client.pem", Type: new(corev1.HostPathFile),
			}}}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var presented string
	labtest.WaitFor(t, 3*time.Minute, "the pod of the image from "+clientRegistryHost+" succeeding on w1", func() error {
		p, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if p.Status.Phase != corev1.PodSucceeded {
			return fmt.Errorf("the pod is %s: %v", p.Status.Phase, p.Status.ContainerStatuses)
		}
		presented = p.Status.ContainerStatuses[0].State.Terminated.Message
		return nil
	})
	certificate, err := pki.ParseCertificate([]byte(presented))
	if err != nil {
		t.Fatalf("the certificate that containerd presents: %v\n%s", err, presented)
	}
	if got, want := certificate.SerialNumber.String(), c.chalkdSerial(t, "w1"); got != want {
		t.Errorf("containerd presents w1's certificate %s, want %s, which its chalkd serves", got, want)
	}
	if err := pods.Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
}
