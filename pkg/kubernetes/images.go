package kubernetes

import (
	"errors"
	"fmt"

	"github.com/chalkos-dev/chalkos/pkg/imageref"
)

// Images are the images the cluster's components run from, as given in the Cluster document: the
// control plane's static pods, the add-ons chalkd applies and the pod sandbox. KubeProxy and Flannel
// are empty for a cluster without them.
type Images struct {
	Etcd                  string `json:"etcd"`
	KubeAPIServer         string `json:"kubeAPIServer"`
	KubeControllerManager string `json:"kubeControllerManager"`
	KubeScheduler         string `json:"kubeScheduler"`
	KubeProxy             string `json:"kubeProxy"`
	CoreDNS               string `json:"coredns"`
	Pause                 string `json:"pause"`
	Flannel               string `json:"flannel"`
}

// imageField is an image of Images with the name of its config field.
type imageField struct {
	field, ref string
	// versioned is set for the components whose tag is their Kubernetes version.
	versioned bool
}

// fields returns the images of the Cluster document's images block with their config names.
func (i Images) fields() []imageField {
	return []imageField{
		{"apiServer", i.KubeAPIServer, true},
		{"controllerManager", i.KubeControllerManager, true},
		{"scheduler", i.KubeScheduler, true},
		{"proxy", i.KubeProxy, true},
		{"etcd", i.Etcd, false},
		{"coredns", i.CoreDNS, false},
		{"pause", i.Pause, false},
	}
}

// validateImages checks that every image is a reference and that the tags of the Kubernetes
// components have their versions. The cluster must have a flannel image if it runs flannel, and
// none otherwise. The versions must pass checkSkew.
func (c Cluster) validateImages() error {
	versions := map[string]imageref.Version{}
	for _, f := range c.Images.fields() {
		if f.field == "proxy" && f.ref == "" {
			continue // The schema of an image with kube-proxy requires the field.
		}
		if f.ref == "" {
			return fmt.Errorf("images.%s: no image", f.field)
		}
		if !f.versioned {
			if _, err := imageref.Parse(f.ref); err != nil {
				return fmt.Errorf("images.%s: %w", f.field, err)
			}
			continue
		}
		v, err := componentVersion(f.field, f.ref)
		if err != nil {
			return err
		}
		versions[f.field] = v
	}
	switch {
	case c.Flannel != nil && c.Images.Flannel == "":
		return errors.New("images.flannel: no image")
	case c.Flannel == nil && c.Images.Flannel != "":
		return errors.New("images.flannel: an image, but the cluster runs no flannel")
	case c.Flannel != nil:
		if _, err := imageref.Parse(c.Images.Flannel); err != nil {
			return fmt.Errorf("images.flannel: %w", err)
		}
	}
	kubelet, err := imageref.ParseVersion(c.Version)
	if err != nil {
		return fmt.Errorf("the image's kubelet: %w", err)
	}
	if err := checkSkew(kubelet, versions); err != nil {
		return err
	}
	if api := versions["apiServer"].Release(); c.APIServerVersion != api {
		return fmt.Errorf("apiServerVersion: %q, but images.apiServer names %s", c.APIServerVersion, api)
	}
	return nil
}

// checkSkew checks the components' versions against each other and the kubelet's with Kubernetes's
// version skew policy, which compares minor versions. v has the versions by config name. The
// policy's limit between kube-proxy and the kubelet follows from the others.
func checkSkew(kubelet imageref.Version, v map[string]imageref.Version) error {
	api := v["apiServer"]
	// Use the order of the fields, so that the error is always about the same field.
	for _, field := range []string{"apiServer", "controllerManager", "scheduler", "proxy"} {
		if version, ok := v[field]; ok && version.Major != kubelet.Major {
			return fmt.Errorf("images.%s: %s is of Kubernetes %d, the image's kubelet %s of Kubernetes %d", field, version, version.Major, kubelet, kubelet.Major)
		}
	}
	switch d := api.Minors(kubelet); {
	case d < 0:
		return fmt.Errorf("images.apiServer: %s is older than the image's kubelet %s; a kubelet must not be newer than the API server, so upgrade the control plane first", api, kubelet.MinorString())
	case d > 3:
		return fmt.Errorf("images.apiServer: %s is %d minors newer than the image's kubelet %s; a kubelet may be at most three minors older than the API server, so upgrade the nodes' images first", api, d, kubelet.MinorString())
	}
	for _, field := range []string{"controllerManager", "scheduler"} {
		switch d := v[field].Minors(api); {
		case d > 0:
			return fmt.Errorf("images.%s: %s is newer than images.apiServer %s; it must not be newer than the API server", field, v[field], api)
		case d < -1:
			return fmt.Errorf("images.%s: %s is %d minors older than images.apiServer %s; it may be at most one minor older", field, v[field], -d, api)
		}
	}
	proxy, ok := v["proxy"]
	if !ok {
		return nil
	}
	switch d := proxy.Minors(api); {
	case d > 0:
		return fmt.Errorf("images.proxy: %s is newer than images.apiServer %s; kube-proxy must not be newer than the API server", proxy, api)
	case d < -3:
		return fmt.Errorf("images.proxy: %s is %d minors older than images.apiServer %s; kube-proxy may be at most three minors older", proxy, -d, api)
	}
	return nil
}

// APIServerVersion returns the Kubernetes version in the tag of images.apiServer.
func (i Images) APIServerVersion() (imageref.Version, error) {
	return componentVersion("apiServer", i.KubeAPIServer)
}

// componentVersion returns the Kubernetes version in the tag of ref, the image of images.<field>.
func componentVersion(field, ref string) (imageref.Version, error) {
	r, err := imageref.Parse(ref)
	if err != nil {
		return imageref.Version{}, fmt.Errorf("images.%s: %w", field, err)
	}
	v, err := r.Version()
	if err != nil {
		return imageref.Version{}, fmt.Errorf("images.%s: %s: %w", field, ref, err)
	}
	return v, nil
}
