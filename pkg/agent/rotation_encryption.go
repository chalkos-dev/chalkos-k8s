package agent

import (
	"context"
	"errors"
	"fmt"
	"log"

	clientv3 "go.etcd.io/etcd/client/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"

	"github.com/chalkos-dev/chalkos/pkg/strs"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// countEncrypted counts the objects of the encrypted resources the node's etcd member holds,
// by the name of the key each is encrypted with, which the API server writes before the
// ciphertext: k8s:enc:<provider>:v1:<name>:.
func countEncrypted(ctx context.Context, cli clientv3.KV) (map[string]uint64, error) {
	counts := map[string]uint64{}
	for _, resource := range kpki.EncryptedResources {
		byKey, err := etcd.CountByKey(ctx, cli, "/registry/"+resource+"/")
		if err != nil {
			return nil, err
		}
		for key, n := range byKey {
			counts[key] += n
		}
	}
	return counts, nil
}

// rewriteRestarts bounds how often the rewrite starts over when the list it pages through
// expired, as one does once etcd compacted the revision the list began at.
const rewriteRestarts = 3

// rewriteEncrypted updates every object of the resources the API server encrypts without
// changing it. The API server writes an object it read with another key than its first, or
// unencrypted, even when nothing changed, so it ends up encrypted with the first key.
func rewriteEncrypted(ctx context.Context, client coreclient.SecretsGetter) (uint64, error) {
	var rewritten uint64
	for _, resource := range kpki.EncryptedResources {
		if resource != "secrets" {
			return rewritten, fmt.Errorf("the agent rewrites secrets alone, not %s", resource)
		}
		// done holds the Secrets rewritten or gone, which a list that starts over skips.
		done := map[string]bool{}
		restarts := 0
		opts := metav1.ListOptions{Limit: 250}
		for {
			if err := ctx.Err(); err != nil {
				return rewritten, err
			}
			list, err := client.Secrets(metav1.NamespaceAll).List(ctx, opts)
			if opts.Continue != "" && (apierrors.IsResourceExpired(err) || apierrors.IsGone(err)) && restarts < rewriteRestarts {
				restarts++
				log.Printf("rotation: the list of secrets expired; listing them again, skipping the %d done", len(done))
				opts.Continue = ""
				continue
			}
			if err != nil {
				return rewritten, err
			}
			for i := range list.Items {
				secret := &list.Items[i]
				id := secret.Namespace + "/" + secret.Name
				if done[id] {
					continue
				}
				err := rewriteSecret(ctx, client.Secrets(secret.Namespace), secret)
				if err != nil && ctx.Err() != nil {
					return rewritten, ctx.Err()
				}
				switch {
				case apierrors.IsNotFound(err):
					// Deleted since it was listed: nothing of it is left to rewrite.
					done[id] = true
				case err != nil:
					return rewritten, fmt.Errorf("rewrite the secret %s: %s", id, whyNot(err))
				default:
					done[id] = true
					rewritten++
				}
			}
			if list.Continue == "" {
				break
			}
			opts.Continue = list.Continue
		}
	}
	log.Printf("rotation: rewrote %s", strs.Count(rewritten, "encrypted object"))
	return rewritten, nil
}

// A conflict invalidates the listed version. Read the latest Secret on
// each retry so an intervening change is never overwritten.
func rewriteSecret(ctx context.Context, secrets coreclient.SecretInterface, secret *corev1.Secret) error {
	retrying := false
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if retrying {
			current, err := secrets.Get(ctx, secret.Name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			secret = current
		}
		retrying = true
		_, err := secrets.Update(ctx, secret, metav1.UpdateOptions{})
		return err
	})
}

// whyNot says why the API server refused a request about a Secret: the reason of its status,
// else its HTTP status, without its message, which may echo the Secret's data; or the error of a
// request that never got an answer, which holds no data.
func whyNot(err error) string {
	if reason := apierrors.ReasonForError(err); reason != metav1.StatusReasonUnknown {
		return string(reason)
	}
	if status, ok := err.(apierrors.APIStatus); ok || errors.As(err, &status) {
		return fmt.Sprintf("HTTP %d", status.Status().Code)
	}
	return err.Error()
}
