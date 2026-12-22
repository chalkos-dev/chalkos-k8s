// Package translate translates a node's config on an image with Kubernetes. It builds two things,
// which the output k8s-cluster renders:
//   - the cluster, from the Node, Cluster and Flannel documents
//   - the node's Kubernetes settings, from its Node, Host, Network and Volume documents
//
// It also reads the Cluster's sandbox image and the objects of the Addon documents.
package translate

// API is the apiVersion of the Kubernetes flavor's kinds.
const API = "k8s.chalkos.dev/v1alpha1"

// deref returns the string that s points to, or "" for nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
