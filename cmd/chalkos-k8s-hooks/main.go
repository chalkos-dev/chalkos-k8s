// Command chalkos-k8s-hooks is the hook program of the k8s flavor. chalkd runs it in a transient
// unit for each call:
//
//	chalkos-k8s-hooks [-socket PATH] [-vtysh PATH -speaker PATH]
//
// -socket is the agent's socket, which the hooks use to query the agent. -vtysh is the path of
// FRR's vtysh, which the status hook uses to read the BGP sessions. It does so only while the file
// -speaker exists.
package main

import (
	"flag"

	"github.com/chalkos-dev/chalkos-k8s/pkg/agent"
	"github.com/chalkos-dev/chalkos-k8s/pkg/hooks"
	"github.com/chalkos-dev/chalkos/pkg/hook"
)

func main() {
	socket := flag.String("socket", agent.Socket, "the agent's socket")
	vtysh := flag.String("vtysh", "", "FRR's vtysh")
	speaker := flag.String("speaker", "", "the file that exists while the node runs BGP")
	flag.Parse()
	hook.Serve(hooks.New(hooks.Options{Socket: *socket, Vtysh: *vtysh, Speaker: *speaker}).Handlers()...)
}
