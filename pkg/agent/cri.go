package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	runtime "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/manifests"
	"github.com/chalkos-dev/chalkos/pkg/poll"
)

// containerdSocket is where containerd serves the CRI, through which the kubelet runs the pods.
const containerdSocket = "/run/containerd/containerd.sock"

// Labels and annotations that the kubelet gives a pod's sandbox.
const (
	podNamespaceLabel = "io.kubernetes.pod.namespace"
	// configSourceAnnotation is configSourceFile for a pod that the kubelet read from a manifest.
	configSourceAnnotation = "kubernetes.io/config.source"
	configSourceFile       = "file"
)

const (
	// staticPodGrace is how long a container gets to stop before containerd kills it. It is the
	// kubelet's default. An etcd without a quorum uses all of it.
	staticPodGrace = 30 * time.Second
	// stopPodsTimeout bounds stopping all of the control plane's pods.
	stopPodsTimeout = 2 * time.Minute
	// listPodsTimeout bounds one look at the control plane's pods.
	listPodsTimeout = 10 * time.Second
)

// stopStaticPods stops the pods of the control plane through containerd and waits until none runs.
// Their manifests must be gone and the kubelet restarted since. Otherwise the kubelet starts them
// again.
func (k *side) stopStaticPods(ctx context.Context) error {
	client, closeClient, err := k.dialContainerd()
	if err != nil {
		return err
	}
	defer closeClient()
	ctx, cancel := context.WithTimeout(ctx, stopPodsTimeout)
	defer cancel()
	return poll.UntilDone(ctx, "", k.timing.Poll, func(ctx context.Context) error {
		pods, err := runningStaticPods(ctx, client)
		if err != nil {
			return fmt.Errorf("list the control plane's pods: %w", err)
		}
		if len(pods) == 0 {
			return nil
		}
		errs := make([]error, len(pods))
		var wg sync.WaitGroup
		for i, p := range pods {
			wg.Go(func() { errs[i] = p.stop(ctx, client) })
		}
		wg.Wait()
		// The next round looks whether they stopped.
		return errors.Join(append(errs, errors.New("the control plane's pods still run"))...)
	})
}

// forcedEtcdRuns reports whether an etcd with --force-new-cluster runs, as RenderForcedEtcd starts it.
// The manifests on disk do not tell, because the kubelet may not have replaced the pod yet.
func (k *side) forcedEtcdRuns(ctx context.Context) (bool, error) {
	client, closeClient, err := k.dialContainerd()
	if err != nil {
		return false, err
	}
	defer closeClient()
	ctx, cancel := context.WithTimeout(ctx, listPodsTimeout)
	defer cancel()
	pods, err := runningStaticPods(ctx, client)
	if err != nil {
		return false, fmt.Errorf("list the control plane's pods: %w", err)
	}
	return slices.ContainsFunc(pods, func(p staticPod) bool { return p.forcedEtcd }), nil
}

// dialContainerd returns a client for containerd's CRI and the function that closes it.
func (k *side) dialContainerd() (runtime.RuntimeServiceClient, func(), error) {
	conn, err := grpc.NewClient("unix://"+k.o.ContainerdSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, err
	}
	return runtime.NewRuntimeServiceClient(conn), func() { conn.Close() }, nil
}

// staticPod is a pod of the control plane as containerd knows it, with its running containers.
type staticPod struct {
	name, sandbox string
	containers    []string
	// forcedEtcd is set for an etcd that runs with --force-new-cluster.
	forcedEtcd bool
}

// runningStaticPods returns the control plane's static pods whose sandbox or a container runs.
func runningStaticPods(ctx context.Context, client runtime.RuntimeServiceClient) ([]staticPod, error) {
	labels := manifests.Labels("")
	delete(labels, manifests.LabelComponent)
	labels[podNamespaceLabel] = "kube-system"
	sandboxes, err := client.ListPodSandbox(ctx, &runtime.ListPodSandboxRequest{Filter: &runtime.PodSandboxFilter{LabelSelector: labels}})
	if err != nil {
		return nil, err
	}
	var pods []staticPod
	for _, s := range sandboxes.Items {
		if s.Annotations[configSourceAnnotation] != configSourceFile {
			continue
		}
		containers, err := client.ListContainers(ctx, &runtime.ListContainersRequest{Filter: &runtime.ContainerFilter{
			PodSandboxId: s.Id, State: &runtime.ContainerStateValue{State: runtime.ContainerState_CONTAINER_RUNNING},
		}})
		if err != nil {
			return nil, err
		}
		if s.State != runtime.PodSandboxState_SANDBOX_READY && len(containers.Containers) == 0 {
			continue
		}
		p := staticPod{name: s.GetMetadata().GetName(), sandbox: s.Id, forcedEtcd: s.Annotations[manifests.ForcedEtcdAnnotation] != ""}
		for _, c := range containers.Containers {
			p.containers = append(p.containers, c.Id)
		}
		pods = append(pods, p)
	}
	return pods, nil
}

// stop stops the pod's containers, then its sandbox.
func (p staticPod) stop(ctx context.Context, client runtime.RuntimeServiceClient) error {
	for _, id := range p.containers {
		if _, err := client.StopContainer(ctx, &runtime.StopContainerRequest{ContainerId: id, Timeout: int64(staticPodGrace / time.Second)}); err != nil {
			return fmt.Errorf("stop the container of %s: %w", p.name, err)
		}
	}
	if _, err := client.StopPodSandbox(ctx, &runtime.StopPodSandboxRequest{PodSandboxId: p.sandbox}); err != nil {
		return fmt.Errorf("stop the pod %s: %w", p.name, err)
	}
	return nil
}
