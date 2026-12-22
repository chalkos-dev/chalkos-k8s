package kubernetes

import (
	"net/netip"
)

// Ports the control plane's components listen on.
const (
	// APIServerPort is the API server's port, on every address of a control-plane node.
	APIServerPort = 6443
	// EtcdClientPort is the port on which a member serves etcd's clients.
	EtcdClientPort = 2379
	// EtcdPeerPort is the port on which a member serves its etcd peers.
	EtcdPeerPort = 2380
	// EtcdMetricsPort serves etcd's metrics and health on the loopback address.
	EtcdMetricsPort = 2381
)

// EtcdClientURL returns the URL at which clients reach the etcd member on the node with the address
// ip.
func EtcdClientURL(ip netip.Addr) string { return httpsURL(ip, EtcdClientPort) }

// EtcdPeerURL returns the URL at which etcd's peers reach the member on the node with the address
// ip.
func EtcdPeerURL(ip netip.Addr) string { return httpsURL(ip, EtcdPeerPort) }

func httpsURL(ip netip.Addr, port int) string {
	return "https://" + netip.AddrPortFrom(ip, uint16(port)).String()
}
