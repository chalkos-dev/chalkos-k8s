package node

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	kpki "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/pki"
	"github.com/chalkos-dev/chalkos/pkg/atomicfile"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/poll"
)

// LockPKI waits for the lock on the control plane's certificates until ctx ends. A node that leaves
// etcd holds it while it removes the static pods, so no renewal renders them again.
//
// The wait polls, because flock cannot be interrupted. A preparation that waits for the node's
// addresses may hold the lock for a long time.
func (s State) LockPKI(ctx context.Context) (unlock func(), err error) {
	err = poll.UntilDone(ctx, "the lock on the control plane's certificates", 100*time.Millisecond, func(context.Context) error {
		var err error
		unlock, err = s.lockPKI(false)
		if err != nil && !errors.Is(err, errPKIBusy) {
			return poll.Permanent{Err: err}
		}
		return err
	})
	return unlock, err
}

// errPKIBusy means that another process is writing the control plane's certificates.
var errPKIBusy = errors.New("the node's Kubernetes files are being prepared")

// lockPKI takes the lock on the control plane's certificates. If another process has it, it waits,
// or fails with errPKIBusy when wait is false. The lock ends with the process, so a crash leaves
// none behind.
func (s State) lockPKI(wait bool) (unlock func(), err error) {
	if err := os.MkdirAll(s.RunDir, 0o755); err != nil {
		return nil, err
	}
	f, err := atomicfile.Lock(s.pkiLock(), 0o600, wait)
	if errors.Is(err, atomicfile.ErrLocked) {
		return nil, errPKIBusy
	}
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

// replaceDir replaces dir with the files in one step. It writes them to a sibling directory and
// exchanges that with dir. Only root can read them, because they include keys.
//
// Static pods mount dir by path. A container started afterwards sees the new files, and a running
// one keeps the old directory. The old directory stays as OldPKI until the next replacement.
func replaceDir(dir string, files map[string][]byte) error {
	next, old := dir+".new", dir+".old"
	if err := writeDir(next, files); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, next, unix.AT_FDCWD, dir, unix.RENAME_EXCHANGE); errors.Is(err, unix.ENOENT) {
		return os.Rename(next, dir)
	} else if err != nil {
		return fmt.Errorf("replace %s: %w", dir, err)
	}
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	return os.Rename(next, old)
}

// writeDir writes the files to a new directory dir. If dir exists, it is left over from an earlier
// attempt and is removed first.
func writeDir(dir string, files map[string][]byte) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := atomicfile.WriteFile(path, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// updateCertificates issues the control plane's certificates and kubeconfigs, unless the ones in PKI
// still fit in. New files restart every static pod, etcd included, and a preparation does not
// reserve etcd's restart. A delivery that changes nothing in the files therefore leaves them alone.
//
// It replaces all files or none. If it replaced only some, a pod that mounts none of those would
// not restart and would stay on the replaced directory. The next replacement removes that
// directory, and etcd reads its certificate again for every new connection.
//
// Certificates that are due for renewal stay until they expire. chalkd renews them, because its
// renewal reserves etcd's restart.
func (s State) updateCertificates(in inputs, now time.Time) error {
	current, err := readDir(s.PKI)
	if err == nil {
		err = kpki.CheckControlPlane(current, in.secrets, in.cluster, in.node, now)
	}
	if err == nil {
		return nil
	}
	// At a boot there are no files yet.
	if !errors.Is(err, fs.ErrNotExist) {
		log.Printf("issuing the control plane's certificates again: %v", err)
	}
	files, err := kpki.ControlPlane(in.secrets, in.cluster, in.node, now)
	if err != nil {
		return err
	}
	return replaceDir(s.PKI, files)
}

// ControlPlaneRenewAt returns when the control plane's certificates are to be renewed, and the
// certificate that expires first. The renewal is due once two thirds of that certificate's lifetime
// have passed.
func (s State) ControlPlaneRenewAt() (time.Time, *x509.Certificate, error) {
	files, err := readDir(s.PKI)
	if err != nil {
		return time.Time{}, nil, err
	}
	leaves, err := kpki.ControlPlaneLeaves(files)
	if err != nil {
		return time.Time{}, nil, err
	}
	var first *x509.Certificate
	for _, cert := range leaves {
		if first == nil || cert.NotAfter.Before(first.NotAfter) {
			first = cert
		}
	}
	return pki.RenewAt(first), first, nil
}

// RenewControlPlane issues the control plane's certificates and kubeconfigs again for the picked
// addresses and replaces them in one step. A bootstrapped node then renders its static pods again,
// and the kubelet restarts them because their certificate hash changed. On any failure the current
// certificates stay.
//
// A running preparation may write the certificates itself, so the renewal waits for it until ctx
// ends.
//
// After an interrupted renewal, static pods may still run on the previous certificates. They are
// then only rendered, because issuing again would remove the certificates they run on. The same
// happens when a static pod is missing.
//
// Changing the static pods restarts the etcd member. A bootstrapped node therefore first calls
// mayRestart, while it holds the lock. If that fails, the renewal fails with its error.
func (s State) RenewControlPlane(ctx context.Context, now time.Time, mayRestart func(context.Context) error) error {
	unlock, err := s.LockPKI(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.CheckPrepared(); err != nil {
		return err
	}
	renders, err := s.rendersStaticPods()
	if err != nil {
		return err
	}
	in, err := s.podInputs()
	if err != nil {
		return err
	}
	if renders {
		if err := mayRestart(ctx); err != nil {
			return err
		}
		if wrote, err := s.refreshFrom(in); err != nil || wrote {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if in.secrets, err = s.ReadSecrets(); err != nil {
		return err
	}
	if err := in.check(); err != nil {
		return err
	}
	files, err := kpki.ControlPlane(in.secrets, in.cluster, in.node, now)
	if err != nil {
		return err
	}
	if err := replaceDir(s.PKI, files); err != nil {
		return err
	}
	if !renders {
		return nil
	}
	if err := s.CheckEtcdData(); err != nil {
		return err
	}
	// "" renders the static pods from the certificates currently in PKI.
	return s.renderFrom(in, "")
}
