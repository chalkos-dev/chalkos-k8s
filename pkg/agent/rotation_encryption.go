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

// countEncrypted counts the objects of the encrypted resources in the node's etcd member by the
// name of the key each is encrypted with. The API server writes that name before the ciphertext, as
// k8s:enc:<provider>:v1:<name>:.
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

// rewriteRestarts bounds how often the rewrite starts over because its paged list expired. A list
// expires once etcd compacts the revision it began at.
const rewriteRestarts = 3

// rewriteEncrypted updates every object of the encrypted resources without changing it. If the API
// server read an object that is unencrypted or not encrypted with its first key, it writes the
// object even though nothing changed, and encrypts it with the first key.
func rewriteEncrypted(ctx context.Context, client coreclient.SecretsGetter) (uint64, error) {
	var rewritten uint64
	for _, resource := range kpki.EncryptedResources {
		if resource != "secrets" {
			return rewritten, fmt.Errorf("the agent rewrites secrets alone, not %s", resource)
		}
		// done holds the Secrets that were rewritten or are gone. A list that starts over skips
		// them.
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
					// It was deleted since it was listed, so there is nothing to rewrite.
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

// rewriteSecret updates the Secret without changing it. After a conflict the listed version is out
// of date, so each retry reads the latest Secret and never overwrites a change made in between.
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

// whyNot says why a request about a Secret failed. For an answer of the API server it returns the
// status reason, or else the HTTP status. It leaves out the message, which may contain the Secret's
// data. If no answer arrived, it returns the request's error, which contains no data.
func whyNot(err error) string {
	if reason := apierrors.ReasonForError(err); reason != metav1.StatusReasonUnknown {
		return string(reason)
	}
	if status, ok := err.(apierrors.APIStatus); ok || errors.As(err, &status) {
		return fmt.Sprintf("HTTP %d", status.Status().Code)
	}
	return err.Error()
}
