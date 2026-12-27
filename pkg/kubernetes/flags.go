package kubernetes

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// APIServerFlags are the flags chalkos sets on the API server. Extra flags must not override them.
// The exceptions are overridableAPIServerFlags and enable-admission-plugins, which adds to
// chalkos's plugins.
var APIServerFlags = []string{
	"advertise-address", "allow-privileged", "authentication-config", "authorization-mode", "client-ca-file",
	"enable-admission-plugins", "enable-bootstrap-token-auth", "encryption-provider-config", "etcd-cafile",
	"etcd-certfile", "etcd-keyfile", "etcd-servers", "kubelet-certificate-authority", "kubelet-client-certificate",
	"kubelet-client-key", "kubelet-preferred-address-types", "profiling", "proxy-client-cert-file",
	"proxy-client-key-file", "requestheader-allowed-names", "requestheader-client-ca-file",
	"requestheader-extra-headers-prefix", "requestheader-group-headers", "requestheader-username-headers",
	"secure-port", "service-account-extend-token-expiration", "service-account-issuer", "service-account-key-file",
	"service-account-max-token-expiration", "service-account-signing-key-file",
	"service-cluster-ip-range", "tls-cert-file", "tls-min-version", "tls-private-key-file",
}

// overridableAPIServerFlags are the flags of APIServerFlags that extra flags may override. They
// tune the API server but do not change who may do what or whom it trusts.
var overridableAPIServerFlags = []string{"kubelet-preferred-address-types", "profiling", "tls-min-version"}

// requiredAdmissionPlugins are the admission plugins that disable-admission-plugins must not
// contain. NodeRestriction limits kubelets to their own Node and pods, and
// ValidatingAdmissionPolicy runs the policy for retired names.
var requiredAdmissionPlugins = []string{"NodeRestriction", "ValidatingAdmissionPolicy"}

// protectedAPIServerFlag reports whether extra flags must not set the API server's flag name. This
// is the case if chalkos sets it, or leaves it out on purpose, as with anonymous-auth.
func protectedAPIServerFlag(name string) bool {
	switch {
	case name == "anonymous-auth":
		return true
	case name == "enable-admission-plugins", slices.Contains(overridableAPIServerFlags, name):
		return false
	}
	return slices.Contains(APIServerFlags, name)
}

// flagConflict is why chalkos refuses a flag that it does not set itself: the flag set by chalkos
// that the other one undoes, or next to which the component does not start with it, and the reason.
type flagConflict struct{ flag, reason string }

var (
	authenticationConflict = flagConflict{"authentication-config", "chalkos configures authentication through " +
		"--authentication-config, and the API server refuses oidc-* flags next to it; chalkos sets no other " +
		"authenticator; grant narrower access with RBAC"}
	authorizationConflict = flagConflict{"authorization-mode", "chalkos sets --authorization-mode=Node,RBAC, " +
		"and the API server refuses this flag next to it; grant access with RBAC"}
	masterConflict = flagConflict{"kubeconfig", "chalkos sets --kubeconfig, which names the node's own API " +
		"server, and this flag replaces that address"}
)

// conflictingAPIServerFlags are the flags, by name, with which the API server refuses to start next
// to the flags chalkos sets.
var conflictingAPIServerFlags = map[string]flagConflict{
	"oidc-issuer-url": authenticationConflict, "oidc-client-id": authenticationConflict,
	"oidc-ca-file": authenticationConflict, "oidc-username-claim": authenticationConflict,
	"oidc-username-prefix": authenticationConflict, "oidc-groups-claim": authenticationConflict,
	"oidc-groups-prefix": authenticationConflict, "oidc-signing-algs": authenticationConflict,
	"oidc-required-claim":  authenticationConflict,
	"authorization-config": authorizationConflict, "authorization-policy-file": authorizationConflict,
	"authorization-webhook-config-file": authorizationConflict,
	"admission-control": {"enable-admission-plugins", "chalkos sets --enable-admission-plugins, and the API " +
		"server refuses this flag next to it; give further plugins in enable-admission-plugins, which adds them to chalkos's"},
	"service-account-signing-endpoint": {"service-account-signing-key-file", "chalkos signs service account " +
		"tokens with --service-account-signing-key-file and verifies them with --service-account-key-file, " +
		"and the API server refuses this flag next to them"},
}

// conflictingEtcdFlags are the flags, by name, that chalkos does not set on etcd and that would undo
// flags it sets.
var conflictingEtcdFlags = map[string]flagConflict{
	"config-file": {"client-cert-auth", "etcd ignores every other flag next to a configuration file, also those " +
		"with which chalkos sets its members and asks for client certificates"},
	"force-new-cluster": {"initial-cluster", "etcd removes every other member at each start with this flag, also " +
		"those that joined later; chalkctl k8s etcd-recover starts etcd with it once"},
	"listen-client-http-urls": {"listen-client-urls", "chalkos sets --listen-client-urls, where etcd asks for " +
		"client certificates, and at an http URL of this flag it does not"},
	"wal-dir": {"data-dir", "chalkos sets --data-dir, the one directory of etcd's pod that outlives it, and " +
		"etcd's log belongs there"},
}

// protectedEtcdFlags are the flags chalkos sets on etcd, except listen-metrics-urls and
// snapshot-count, which only tune it. They cover the member's name, data directory, addresses and
// initial cluster, on which the agent's membership calls rely, and whose certificates etcd accepts.
var protectedEtcdFlags = []string{
	"advertise-client-urls", "cert-file", "client-cert-auth", "data-dir", "initial-advertise-peer-urls",
	"initial-cluster", "initial-cluster-state", "key-file", "listen-client-urls", "listen-peer-urls", "name",
	"peer-cert-file", "peer-client-cert-auth", "peer-key-file", "peer-trusted-ca-file", "trusted-ca-file",
}

// protectedControllerManagerFlags are the controller-manager's flags for its credentials, the CAs it
// trusts, the CA it gives to pods and the key it signs service-account tokens with.
// protectedControllerManagerFlag adds the signers.
var protectedControllerManagerFlags = []string{
	"authentication-kubeconfig", "authorization-kubeconfig", "client-ca-file", "kubeconfig",
	"requestheader-client-ca-file", "root-ca-file", "service-account-private-key-file",
	"use-service-account-credentials",
}

// protectedControllerManagerFlag reports whether extra flags must not set the controller-manager's
// flag name. Chalkos sets the signers. Only the lifetime of the certificates they issue can be
// changed.
func protectedControllerManagerFlag(name string) bool {
	return slices.Contains(protectedControllerManagerFlags, name) ||
		strings.HasPrefix(name, "cluster-signing-") && name != "cluster-signing-duration"
}

// protectedSchedulerFlags are the scheduler's flags for its credentials. The scheduler ignores
// kubeconfig next to config, but config stays open: no file of the operator's reaches the pod, so it
// can only keep the scheduler from starting.
var protectedSchedulerFlags = []string{"authentication-kubeconfig", "authorization-kubeconfig", "kubeconfig"}

// protectedKubeletFlags are the kubelet's flags that chalkos sets. Extra flags come last on the
// kubelet's command line, so they would override these. They cover the paths of its configuration,
// credentials, credential provider, certificates and static pods, the node's name, addresses,
// provider ID, labels and taints, and who may use its API.
var protectedKubeletFlags = []string{
	"anonymous-auth", "authentication-token-webhook", "authorization-mode", "bootstrap-kubeconfig",
	"cert-dir", "client-ca-file", "config", "config-dir", "hostname-override",
	"image-credential-provider-bin-dir", "image-credential-provider-config", "kubeconfig", "node-ip",
	"node-labels", "pod-manifest-path", "provider-id", "read-only-port", "register-with-taints",
	"rotate-certificates", "tls-cert-file", "tls-private-key-file",
}

// FlagName returns a flag's name as the Kubernetes components read it. They accept _ for -, so
// anonymous_auth sets --anonymous-auth.
func FlagName(name string) string { return strings.ReplaceAll(name, "_", "-") }

// flagNamePattern matches the allowed flag names. Flags reach the components as --name=value, so a
// name with = or whitespace, or a leading -, would set a different flag.
var flagNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// validateExtraArgs refuses the flags that ValidateFlags refuses. The error includes their
// component.
func (c Cluster) validateExtraArgs() error {
	for _, component := range slices.Sorted(maps.Keys(c.ExtraArgs)) {
		if err := ValidateFlags(component, c.ExtraArgs[component]); err != nil {
			return fmt.Errorf("extraArgs: %s %w", component, err)
		}
	}
	return nil
}

// ValidateFlags refuses extra flags of a component, such as kube-apiserver or kubelet. Errors start
// with the flag. It refuses:
//   - flags that flagNamePattern does not match
//   - protected flags, in any spelling
//   - flags that conflict with chalkos's own
//   - requiredAdmissionPlugins in the API server's disable-admission-plugins
//   - kubelet flags with whitespace, quotes, control characters or backslashes. The kubelet gets
//     its flags through KUBELET_ARGS from an environment file, where systemd drops backslashes.
//     ExecStart then splits the value at whitespace and drops quotes.
func ValidateFlags(component string, flags map[string]string) error {
	protected := map[string]func(string) bool{
		"etcd":                    func(name string) bool { return slices.Contains(protectedEtcdFlags, name) },
		"kube-apiserver":          protectedAPIServerFlag,
		"kube-controller-manager": protectedControllerManagerFlag,
		"kube-scheduler":          func(name string) bool { return slices.Contains(protectedSchedulerFlags, name) },
		"kubelet":                 func(name string) bool { return slices.Contains(protectedKubeletFlags, name) },
	}
	conflicting := map[string]map[string]flagConflict{
		"etcd":                    conflictingEtcdFlags,
		"kube-apiserver":          conflictingAPIServerFlags,
		"kube-controller-manager": {"master": masterConflict},
		"kube-scheduler":          {"master": masterConflict},
	}
	for _, name := range slices.Sorted(maps.Keys(flags)) {
		if !flagNamePattern.MatchString(name) {
			return fmt.Errorf("flag %q: a flag's name is letters, digits, _, . and -, without the leading dashes", name)
		}
		if p := protected[component]; p != nil && p(FlagName(name)) {
			err := fmt.Errorf("--%s is set by chalkos and cannot be overridden", name)
			if component == "kubelet" && (FlagName(name) == "node-labels" || FlagName(name) == "register-with-taints") {
				err = fmt.Errorf("%w; give the node's labels and taints in the Node document's labels and taints", err)
			}
			if component == "kubelet" && FlagName(name) == "provider-id" {
				err = fmt.Errorf("%w; give the node's provider ID in the Node document's providerID", err)
			}
			return err
		}
		if conflict, ok := conflicting[component][FlagName(name)]; ok {
			return fmt.Errorf("--%s conflicts with --%s: %s", name, conflict.flag, conflict.reason)
		}
		if component != "kube-apiserver" {
			if component == "kubelet" && !KubeletArgument(name+flags[name]) {
				return fmt.Errorf("--%s=%q: the kubelet's flags cannot hold whitespace, quotes, control characters or backslashes", name, flags[name])
			}
			continue
		}
		if FlagName(name) == "disable-admission-plugins" {
			for _, p := range plugins(flags[name]) {
				if slices.Contains(requiredAdmissionPlugins, p) {
					return fmt.Errorf("--%s names %s, which chalkos needs", name, p)
				}
			}
		}
	}
	return nil
}

// KubeletArgument reports whether s can be part of one of the kubelet's arguments. It must have no
// whitespace, quote, control character or backslash. The kubelet gets its arguments through a
// variable in an environment file, which drops backslashes. ExecStart then splits the value at
// whitespace and strips quotes.
func KubeletArgument(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' || r == '\'' || r == '"'
	})
}

// MergeFlags returns a component's flags: base, overridden by the extra flags. The API server's
// enable-admission-plugins, in any spelling, is added to the base's plugins and does not replace
// them.
func MergeFlags(component string, base, extra map[string]string) map[string]string {
	merged := maps.Clone(base)
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		const admission = "enable-admission-plugins"
		if component != "kube-apiserver" || FlagName(name) != admission {
			merged[name] = extra[name]
			continue
		}
		list := plugins(merged[admission])
		for _, p := range plugins(extra[name]) {
			if !slices.Contains(list, p) {
				list = append(list, p)
			}
		}
		merged[admission] = strings.Join(list, ",")
	}
	return merged
}

// plugins returns the admission plugins of a comma-separated list.
func plugins(list string) []string {
	var out []string
	for p := range strings.SplitSeq(list, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
