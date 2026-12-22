package render

import (
	"os"
	"path/filepath"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/refusals"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/clusterregistry"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/translate"
)

// Registry writes the output k8s-registry into out if the node serves the cluster registry. It does
// if one of its static addresses is an endpoint of the ClusterRegistry. The files are:
//   - registry.env has the port for k8s-registry.service.
//   - registry.nft is the firewall table that marks the port with mark.
//   - reader-cas.pem has the reader CAs, which the unit loads as a credential. It is empty if
//     there are none.
//
// On other nodes nothing is written, and the unit does not start.
func Registry(in Input, mark, out string) error {
	found := in.Documents.Of(translate.API, clusterregistry.Kind)
	if len(found) == 0 {
		return nil
	}
	var spec clusterregistry.Spec
	if err := found[0].DecodeSpec(&spec); err != nil {
		return err
	}
	r, err := clusterregistry.New(spec)
	if err != nil {
		return refusals.Errorf(clusterregistry.Kind, found[0].Name, "spec", "%s", err)
	}
	if _, ok := r.Serving(clusterregistry.Addrs(config.StaticAddresses(in.Documents))); !ok {
		return nil
	}
	for name, data := range map[string]string{
		"registry.env":   r.Env(),
		"registry.nft":   clusterregistry.Firewall(r.Port, mark),
		"reader-cas.pem": r.ReaderCAs,
	} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(data), 0o644); err != nil {
			return err
		}
	}
	return nil
}
