package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// TestCountEncrypted counts the objects under each key in a real etcd member, with more objects
// than fit on one page.
func TestCountEncrypted(t *testing.T) {
	s, cli, _ := memberNode(t)
	ctx := context.Background()
	for i := range 450 {
		if _, err := cli.Put(ctx, fmt.Sprintf("/registry/secrets/default/old-%03d", i), "k8s:enc:secretbox:v1:chalkos:\x00ciphertext"); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{
		"/registry/secrets/kube-system/new":  "k8s:enc:secretbox:v1:chalkos-20261009t120000z:ciphertext:with:colons",
		"/registry/secrets/default/plain":    "k8s\x00\n\x0fv1\x12\x06Secret",
		"/registry/configmaps/default/other": "k8s:enc:secretbox:v1:chalkos:not-a-secret",
		"/registry/secretsx/default/other":   "k8s:enc:secretbox:v1:chalkos:not-a-secret",
	} {
		if _, err := cli.Put(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := agentOf(s).Encrypted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]uint64{"chalkos": 450, "chalkos-20261009t120000z": 1, "": 1}
	if got := resp.ByKey; !maps.Equal(got, want) {
		t.Errorf("counts %v, want %v", got, want)
	}
}

// TestRewriteEncrypted checks that every Secret is updated without a change and that the counts
// follow.
func TestRewriteEncrypted(t *testing.T) {
	s, _, _ := memberNode(t)
	var objects []runtime.Object
	for i := range 3 {
		objects = append(objects, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: fmt.Sprintf("s%d", i)}, Data: map[string][]byte{"k": []byte("v")}})
	}
	client := withAPI(s, objects...)
	rewritten, _, err := agentOf(s).Reencrypt(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rewritten != 3 {
		t.Errorf("rewrote %d secrets, want 3", rewritten)
	}
	updates := 0
	for _, a := range client.Actions() {
		if a.GetVerb() == "update" && a.GetResource().Resource == "secrets" {
			updates++
		}
	}
	if updates != 3 {
		t.Errorf("%d updates, want one of each secret", updates)
	}
	for _, name := range []string{"s0", "s1", "s2"} {
		got, err := client.CoreV1().Secrets("ns").Get(context.Background(), name, metav1.GetOptions{})
		if err != nil || string(got.Data["k"]) != "v" {
			t.Errorf("%s changed: %v", name, err)
		}
	}
}

// TestRewriteEncryptedRetriesAndSkips checks that a Secret that changed since it was listed is read
// again and rewritten. One that was deleted since is skipped.
func TestRewriteEncryptedRetriesAndSkips(t *testing.T) {
	var objects []runtime.Object
	for i := range 3 {
		objects = append(objects, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: fmt.Sprintf("s%d", i)}, Data: map[string][]byte{"k": []byte("v")}})
	}
	client := fake.NewClientset(objects...)
	conflicted := false
	client.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		secret := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		switch {
		case secret.Name == "s1" && !conflicted:
			conflicted = true
			changed := secret.DeepCopy()
			changed.Data["k"] = []byte("updated")
			if err := client.Tracker().Update(action.GetResource(), changed, secret.Namespace); err != nil {
				t.Fatal(err)
			}
			return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), "s1", errors.New("the object has been modified"))
		case secret.Name == "s1":
			if string(secret.Data["k"]) != "updated" {
				t.Error("conflict retry used stale data")
			}
		case secret.Name == "s2":
			return true, nil, apierrors.NewNotFound(corev1.Resource("secrets"), "s2")
		}
		return false, nil, nil
	})
	rewritten, err := rewriteEncrypted(t.Context(), client.CoreV1())
	if err != nil {
		t.Fatal(err)
	}
	if !conflicted || rewritten != 2 {
		t.Errorf("rewrote %d secrets after a conflict on s1 and s2 deleted, want 2", rewritten)
	}
	gets := 0
	for _, a := range client.Actions() {
		if a.GetVerb() == "get" && a.GetResource().Resource == "secrets" {
			gets++
		}
	}
	if gets != 1 {
		t.Errorf("%d reads of a Secret, want s1 read again after its conflict", gets)
	}
}

// TestRewriteEncryptedPages checks that the rewrite lists Secrets in pages. When the list expires
// it starts over, but still rewrites each Secret only once.
func TestRewriteEncryptedPages(t *testing.T) {
	var objects []runtime.Object
	var all []corev1.Secret
	for i := range 5 {
		secret := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: fmt.Sprintf("s%d", i)}}
		all = append(all, secret)
		objects = append(objects, &secret)
	}
	client := fake.NewClientset(objects...)
	expired, lists := false, 0
	client.PrependReactor("list", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		lists++
		opts := action.(k8stesting.ListActionImpl).ListOptions
		if opts.Limit <= 0 {
			t.Errorf("listed without a limit")
		}
		from, _ := strconv.Atoi(opts.Continue)
		if from > 0 && !expired {
			expired = true
			return true, nil, apierrors.NewResourceExpired("the list expired")
		}
		to := min(from+2, len(all))
		list := &corev1.SecretList{Items: slices.Clone(all[from:to])}
		if to < len(all) {
			list.Continue = strconv.Itoa(to)
		}
		return true, list, nil
	})
	rewritten, err := rewriteEncrypted(t.Context(), client.CoreV1())
	if err != nil {
		t.Fatal(err)
	}
	if !expired || lists != 5 {
		t.Errorf("%d lists, want the first page, an expired second, and the three pages again", lists)
	}
	updated := map[string]int{}
	for _, a := range client.Actions() {
		if a.GetVerb() == "update" && a.GetResource().Resource == "secrets" {
			updated[a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).Name]++
		}
	}
	if rewritten != 5 || len(updated) != 5 {
		t.Errorf("rewrote %d secrets, updated %v, want each of the 5 once", rewritten, updated)
	}
	for name, n := range updated {
		if n != 1 {
			t.Errorf("%s updated %d times", name, n)
		}
	}
}

// TestRewriteEncryptedErrorsHoldNoData checks that the error of a failed rewrite has the Secret's
// name and the reason, but nothing the API server echoed of its data.
func TestRewriteEncryptedErrorsHoldNoData(t *testing.T) {
	client := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "s0"}, Data: map[string][]byte{"k": []byte("hunter2")}})
	fail := apierrors.NewGenericServerResponse(500, "update", corev1.Resource("secrets"), "s0", "data.k: hunter2", 0, true)
	fail.ErrStatus.Reason = ""
	client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, fail })
	_, err := rewriteEncrypted(t.Context(), client.CoreV1())
	if err == nil || !strings.Contains(err.Error(), "ns/s0") || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v, want one naming ns/s0 and the HTTP status alone", err)
	}
	client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("connection reset by peer")
	})
	_, err = rewriteEncrypted(t.Context(), client.CoreV1())
	if err == nil || !strings.Contains(err.Error(), "connection reset by peer") {
		t.Errorf("err = %v, want one saying why", err)
	}
}

// A cancelled run reports only completed writes. A new run reads the full list again and checks the
// resulting key counts in etcd.
func TestReencryptAfterCancellation(t *testing.T) {
	s, cli, _ := memberNode(t)
	a := agentOf(s)
	share, err := s.k.state.ReadSecrets()
	if err != nil {
		t.Fatal(err)
	}
	current := share.EncryptionKeyName
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := withAPI(s)
	writeKey := func(name, key string) {
		if _, err := cli.Put(t.Context(), "/registry/secrets/ns/"+name, "k8s:enc:secretbox:v1:"+key+":data"); err != nil {
			t.Fatal(err)
		}
	}
	writeKey("first", "old")
	writeKey("second", "old")
	lists := 0
	client.PrependReactor("list", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		lists++
		page := &corev1.SecretList{}
		name := "second"
		if action.(k8stesting.ListActionImpl).ListOptions.Continue == "" {
			name = "first"
			page.Continue = "next"
		}
		page.Items = []corev1.Secret{{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}}}
		return true, page, nil
	})
	client.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		secret := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		writeKey(secret.Name, current)
		if lists == 1 {
			cancel()
		}
		return true, secret, nil
	})
	n, _, err := a.Reencrypt(ctx)
	if !errors.Is(err, context.Canceled) || n != 1 || lists != 1 {
		t.Fatalf("interrupted after %d writes and %d lists: %v", n, lists, err)
	}
	partial, err := a.Encrypted(t.Context())
	if err != nil || partial.Old() != 1 || partial.ByKey[current] != 1 {
		t.Fatalf("partial counts %+v: %v", partial, err)
	}
	n, final, err := a.Reencrypt(t.Context())
	if err != nil || n != 2 || lists != 3 || final.Old() != 0 || final.ByKey[current] != 2 {
		t.Fatalf("retry after %d writes and %d lists: %+v, %v", n, lists, final, err)
	}
}
