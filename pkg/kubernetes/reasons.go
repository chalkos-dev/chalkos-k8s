package kubernetes

import (
	"github.com/chalkos-dev/chalkos/pkg/reason"
)

// Group is the Kubernetes flavor's API group, the domain of its reasons.
const Group = "k8s.chalkos.dev"

// The Kubernetes flavor's reasons.
var (
	// ReasonRevokedListFull: the retired names' list has no room for another name.
	ReasonRevokedListFull = reason.Reason{Domain: Group, Name: "REVOKED_LIST_FULL"}
	// ReasonBootstrappedAlready: the node is already an etcd member of a cluster.
	ReasonBootstrappedAlready = reason.Reason{Domain: Group, Name: "BOOTSTRAPPED_ALREADY"}
	// ReasonNotAControlPlane: the node cannot sign node certificates, because it is not a control
	// plane.
	ReasonNotAControlPlane = reason.Reason{Domain: Group, Name: "NOT_A_CONTROL_PLANE"}
	// ReasonNotIssuable: according to the node's trust, no certificate may currently be issued for
	// the name.
	ReasonNotIssuable = reason.Reason{Domain: Group, Name: "NOT_ISSUABLE"}
	// ReasonBadCertificateRequest: the certificate request is malformed, unsigned or for a key
	// other than ECDSA P-256.
	ReasonBadCertificateRequest = reason.Reason{Domain: Group, Name: "BAD_CERTIFICATE_REQUEST"}
	// ReasonBadNodeName: the name is not a valid Kubernetes node name, so no node could register
	// with it.
	ReasonBadNodeName = reason.Reason{Domain: Group, Name: "BAD_NODE_NAME"}
)
