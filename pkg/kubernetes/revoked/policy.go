package revoked

import (
	"strconv"
	"strings"
	"unicode/utf8"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	admissionv1ac "k8s.io/client-go/applyconfigurations/admissionregistration/v1"

	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
)

// Policy returns the admission policy that denies every write by a node with a retired name, and
// its binding. The kubelet of a retired node can then no longer update its Node or its pods, renew
// its client certificate through a CSR or request a serving certificate.
//
//   - The policy lists the names inline and takes no parameters. A policy with parameters denies
//     every request it matches, from any user, until its informer has read them.
//   - Its failure policy is Fail: if the API server cannot evaluate it, a node's write is denied.
//
// chalkd applies the policy again whenever the list changes.
func Policy(l List) (*admissionv1ac.ValidatingAdmissionPolicyApplyConfiguration, *admissionv1ac.ValidatingAdmissionPolicyBindingApplyConfiguration) {
	policy := admissionv1ac.ValidatingAdmissionPolicy(Name).
		WithSpec(admissionv1ac.ValidatingAdmissionPolicySpec().
			WithFailurePolicy(admissionv1.Fail).
			// Include subresources, because the kubelet writes nodes/status and pods/status.
			WithMatchConstraints(admissionv1ac.MatchResources().
				WithResourceRules(admissionv1ac.NamedRuleWithOperations().
					WithAPIGroups("*").
					WithAPIVersions("*").
					WithResources("*/*").
					WithOperations(admissionv1.Create, admissionv1.Update, admissionv1.Delete, admissionv1.Connect))).
			// The policy skips requests that do not come from a node.
			WithMatchConditions(admissionv1ac.MatchCondition().
				WithName("node").
				WithExpression("request.userInfo.username.startsWith("+strconv.Quote(kpki.NodeUserPrefix)+")")).
			WithVariables(
				admissionv1ac.Variable().WithName("retired").WithExpression(literal(l)),
				admissionv1ac.Variable().WithName("node").WithExpression("request.userInfo.username.substring("+strconv.Itoa(len(kpki.NodeUserPrefix))+")"),
			).
			WithValidations(admissionv1ac.Validation().
				WithExpression("!(variables.node in variables.retired)").
				WithMessageExpression(`"node " + variables.node + " is retired"`).
				WithMessage("the node is retired").
				WithReason("Forbidden")))
	binding := admissionv1ac.ValidatingAdmissionPolicyBinding(Name).
		WithSpec(admissionv1ac.ValidatingAdmissionPolicyBindingSpec().
			WithPolicyName(Name).
			WithValidationActions(admissionv1.Deny))
	return policy, binding
}

// MaxLiteralLength is the longest list of retired names the policy may have, in code points. The
// API server does not compile CEL expressions of more than 100,000 code points. The difference
// leaves room for names that other control planes retire at the same time, because each checks only
// the list it has read.
const MaxLiteralLength = 90_000

// LiteralLength returns the length of the policy's list of retired names, in code points. It must
// not exceed MaxLiteralLength.
func LiteralLength(l List) int {
	return utf8.RuneCountInString(literal(l))
}

// literal returns the retired names as a CEL list. strconv.Quote is safe here, because Go and CEL
// quote valid UTF-8 the same way. They differ only for invalid UTF-8: Go writes \xNN for a byte,
// which CEL reads as a code point. This cannot occur, because the names are decoded from JSON,
// which replaces invalid UTF-8.
func literal(l List) string {
	quoted := make([]string, len(l))
	for i, name := range l {
		quoted[i] = strconv.Quote(name)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
