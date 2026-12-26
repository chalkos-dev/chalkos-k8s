package node

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
	"github.com/chalkos-dev/chalkos/pkg/materials"
)

// State is the node's Kubernetes state in the files at its paths: the materials, the markers of its
// etcd membership and preparation, its addresses, and its static pods.
type State struct {
	Paths
}

// ErrNoCluster means that the node is in no Kubernetes cluster: its config holds neither a Node nor
// a Cluster document, so the output k8s-cluster has no cluster file.
var ErrNoCluster = errors.New("the node's config gives no Kubernetes cluster for this image")

// ErrNoMaterials means that the node has no Kubernetes materials yet.
var ErrNoMaterials = errors.New("the node has no Kubernetes materials; deliver them with chalkctl install or chalkctl config apply --materials")

// ReadSecrets reads the node's Kubernetes materials from the unit's credentials and validates them
// for the node's kind.
//
// A unit gets its credentials when it starts, and k8s-agent again when it is reloaded. A read
// during a reload can therefore mix the materials of two deliveries. The validation refuses a
// certificate whose key is from the other delivery. Any other mix is replaced soon: after its
// reloads, chalkd restarts the units whose materials the delivery changed. The agent then reads
// them again, and k8s-prepare replaces the control plane's certificates if they do not fit them.
func (s State) ReadSecrets() (kpki.Secrets, error) {
	secrets, err := kpki.ReadSecrets(func(name string) (materials.Files, error) { return ReadGranted(s.Credentials, name) })
	if errors.Is(err, fs.ErrNotExist) {
		return kpki.Secrets{}, ErrNoMaterials
	}
	if err != nil {
		return kpki.Secrets{}, err
	}
	if err := secrets.Validate(secrets.Kind(), ""); err != nil {
		return kpki.Secrets{}, err
	}
	return secrets, nil
}

// ErrEtcdDataMissing means that etcd's data directory is empty although the node initialised etcd,
// for example after /var/lib/etcd alone was emptied. etcd would start a new, empty cluster.
var ErrEtcdDataMissing = errors.New("etcd data is missing on a node whose cluster was initialised; restore etcd or reinstall the node")

// EtcdInitialised reports whether etcd on this node has been ready since the bootstrap.
func (s State) EtcdInitialised() (bool, error) {
	return marked(s.EtcdInitialisedMarker())
}

// MarkJoining records that the node starts to join the cluster at the endpoint.
func (s State) MarkJoining(endpoint string) error {
	return atomicfile.WriteFile(s.JoiningMarker(), []byte(endpoint+"\n"), 0o644)
}

// MarkJoined records that the node joined the cluster. From then on it is a bootstrapped control
// plane that renders its static pods at boot. It writes the bootstrapped marker before it removes
// the joining one, so the node always has at least one of them.
func (s State) MarkJoined(now time.Time) error {
	if err := s.MarkBootstrapped(now); err != nil {
		return fmt.Errorf("record the join: %w", err)
	}
	return removeIfExists(s.JoiningMarker())
}

// MarkBootstrapped records that the node is a bootstrapped control plane, which renders its
// static pods at boot.
func (s State) MarkBootstrapped(now time.Time) error {
	return markAt(s.BootstrappedMarker(), now)
}

// ClearMembership removes what makes the node an etcd member at boot: the bootstrapped,
// etcd-initialised and joining markers, the initial cluster and, last, the pin. etcd's data stays.
// Call MarkLeft first.
func (s State) ClearMembership() error {
	for _, f := range []string{s.BootstrappedMarker(), s.EtcdInitialisedMarker(), s.EtcdInitialCluster(), s.JoiningMarker(), s.Pin()} {
		if err := removeIfExists(f); err != nil {
			return err
		}
	}
	return nil
}

// MarkLeft records that the node left etcd. Call it before deleting the etcd data and before
// ClearMembership. A node that is interrupted during these steps then never looks like one that has
// yet to join.
func (s State) MarkLeft(now time.Time) error {
	return markAt(s.LeftMarker(), now)
}

// RemoveEtcdData deletes etcd's data but keeps its directory.
func (s State) RemoveEtcdData() error {
	return emptyDir(s.EtcdData)
}

// emptyDir removes everything in dir but keeps dir. A missing dir counts as empty.
func emptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// EtcdHasData reports whether etcd's data directory holds anything.
func (s State) EtcdHasData() (bool, error) {
	entries, err := os.ReadDir(s.EtcdData)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}

// Prepared reports whether the last preparation finished successfully. It is false while one runs.
func (s State) Prepared() (bool, error) {
	return marked(s.PreparedMarker())
}

// ErrNotPrepared means that the node's Kubernetes files are not prepared, because the last
// preparation is still running or failed.
var ErrNotPrepared = errors.New("the node's Kubernetes files are not prepared yet")

// CheckPrepared returns ErrNotPrepared unless the last preparation finished successfully.
func (s State) CheckPrepared() error {
	prepared, err := s.Prepared()
	if err != nil {
		return err
	}
	if !prepared {
		return ErrNotPrepared
	}
	return nil
}

// PreparationError returns why the last preparation failed, or "" if it did not fail.
func (s State) PreparationError() (string, error) {
	data, err := os.ReadFile(s.PrepareError())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// MarkEtcdInitialised records that etcd was ready. It keeps an existing marker.
func (s State) MarkEtcdInitialised(now time.Time) error {
	initialised, err := s.EtcdInitialised()
	if err != nil || initialised {
		return err
	}
	return markAt(s.EtcdInitialisedMarker(), now)
}

// CheckEtcdData refuses an empty etcd data directory once etcd was initialised. Without the marker,
// an empty directory means that a bootstrap was interrupted before etcd became ready. Such a
// bootstrap may be retried.
func (s State) CheckEtcdData() error {
	initialised, err := s.EtcdInitialised()
	if err != nil || !initialised {
		return err
	}
	hasData, err := s.EtcdHasData()
	if err != nil {
		return err
	}
	if !hasData {
		return ErrEtcdDataMissing
	}
	return nil
}

// WriteInitialCluster records the initial cluster that the node's etcd joins with.
func (s State) WriteInitialCluster(initialCluster string) error {
	return atomicfile.WriteFile(s.EtcdInitialCluster(), []byte(initialCluster+"\n"), 0o644)
}

// ReadInitialCluster returns the initial cluster the node joined with, or "" if it started its own.
func (s State) ReadInitialCluster() (string, error) {
	data, err := os.ReadFile(s.EtcdInitialCluster())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	initial := strings.TrimSpace(string(data))
	if initial == "" {
		return "", fmt.Errorf("%s is empty", s.EtcdInitialCluster())
	}
	return initial, nil
}

// marked reports whether a marker file exists. Any error other than "does not exist" is returned.
func marked(path string) (bool, error) {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// markAt writes the marker at path. Its content is the time now.
func markAt(path string, now time.Time) error {
	return atomicfile.WriteFile(path, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o644)
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
