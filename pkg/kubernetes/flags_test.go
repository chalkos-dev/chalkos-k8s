package kubernetes

import (
	"strings"
	"testing"
)

// Extra flags may tune etcd, the controller-manager and the scheduler, but not change a component's
// identity, etcd's members, or whom the components trust. The flags are written out here, so the
// test fails if one is dropped from the lists in flags.go.
func TestValidateFlagsOfControlPlaneComponents(t *testing.T) {
	const protected = " is set by chalkos and cannot be overridden"
	for component, tc := range map[string]struct {
		protected []string
		// conflicting are flags chalkos does not set, by the flag of chalkos's that they undo.
		conflicting map[string]string
		open        []string
	}{
		"etcd": {
			protected: []string{
				"advertise-client-urls", "cert-file", "client-cert-auth", "data-dir", "initial-advertise-peer-urls",
				"initial-cluster", "initial-cluster-state", "key-file", "listen-client-urls", "listen-peer-urls", "name",
				"peer-cert-file", "peer-client-cert-auth", "peer-key-file", "peer-trusted-ca-file", "trusted-ca-file",
				"client_cert_auth",
			},
			conflicting: map[string]string{
				"config-file": "client-cert-auth", "listen-client-http-urls": "listen-client-urls", "wal-dir": "data-dir",
				"wal_dir": "data-dir", "force-new-cluster": "initial-cluster", "force_new_cluster": "initial-cluster",
			},
			open: []string{
				"auto-compaction-retention", "election-timeout", "heartbeat-interval",
				"listen-metrics-urls", "quota-backend-bytes", "snapshot-count",
			},
		},
		"kube-controller-manager": {
			protected: []string{
				"authentication-kubeconfig", "authorization-kubeconfig", "client-ca-file",
				"cluster-signing-kubelet-serving-cert-file", "kubeconfig", "requestheader-client-ca-file",
				"root-ca-file", "service-account-private-key-file", "use-service-account-credentials",
				"root_ca_file",
			},
			conflicting: map[string]string{"master": "kubeconfig"},
			open: []string{
				"allocate-node-cidrs", "bind-address", "cloud-provider", "cluster-signing-duration", "controllers",
				"leader-elect", "node-monitor-grace-period", "profiling",
			},
		},
		"kube-scheduler": {
			protected:   []string{"authentication-kubeconfig", "authorization-kubeconfig", "kubeconfig", "authorization_kubeconfig"},
			conflicting: map[string]string{"master": "kubeconfig"},
			open:        []string{"bind-address", "config", "kube-api-qps", "leader-elect", "profiling"},
		},
	} {
		for _, name := range tc.protected {
			if err := ValidateFlags(component, map[string]string{name: "x"}); err == nil || err.Error() != "--"+name+protected {
				t.Errorf("%s --%s: err = %v, want it protected", component, name, err)
			}
		}
		for name, flag := range tc.conflicting {
			want := "--" + name + " conflicts with --" + flag + ": "
			if err := ValidateFlags(component, map[string]string{name: "x"}); err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("%s --%s: err = %v, want %s", component, name, err, want)
			}
		}
		for _, name := range tc.open {
			if err := ValidateFlags(component, map[string]string{name: "x"}); err != nil {
				t.Errorf("%s: %v, want it accepted", component, err)
			}
		}
	}
}
