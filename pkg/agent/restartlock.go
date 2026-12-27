package agent

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/etcd"
)

// RestartLock is etcd's restart reservation as chalkctl k8s etcd-restart-lock shows it: its
// holder, empty when no one holds it, since when, how long it lasts still at most, its lease's
// length, and the lease's ID in hex.
type RestartLock struct {
	Holder  string    `json:"holder"`
	Since   time.Time `json:"since"`
	TTL     string    `json:"ttl"`
	Lease   string    `json:"lease"`
	LeaseID string    `json:"leaseID"`
}

// RestartLock reads etcd's restart reservation through the node's own member, which must be one.
// Since is when its lease was granted, as a holder that reserves again moves it to a new lease.
func (a *Agent) RestartLock(ctx context.Context) (RestartLock, error) {
	k := a.k
	cp, err := k.etcdMember()
	if err != nil {
		return RestartLock{}, err
	}
	cli, err := k.dialEtcd(cp.cluster, cp.share)
	if err != nil {
		return RestartLock{}, err
	}
	defer cli.Close()
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	r, err := cli.Reservation(ctx, etcdRestartKey)
	if err != nil || r.Holder == "" {
		return RestartLock{}, err
	}
	return RestartLock{
		Holder:  r.Holder,
		Since:   time.Now().Add(r.TTL - r.Granted).UTC().Truncate(time.Second),
		TTL:     r.TTL.String(),
		Lease:   r.Granted.String(),
		LeaseID: strconv.FormatInt(r.Lease, 16),
	}, nil
}

// RestartUnlockArgs name the reservation etcd-restart-unlock deletes: its holder, and the ID in
// hex of its lease, empty for any, as etcd-restart-lock shows them.
type RestartUnlockArgs struct {
	Holder string `json:"holder"`
	Lease  string `json:"lease"`
}

// RestartUnlocked is what RestartUnlock did: whether it deleted the reservation, and its holder.
type RestartUnlocked struct {
	Deleted bool   `json:"deleted"`
	Holder  string `json:"holder"`
}

// RestartUnlock deletes etcd's restart reservation while the holder named holds it, on the lease
// named unless that is empty, as after a node that holds it was lost, and the mark of the holder's
// renewal. It refuses when another holder or lease holds it, as when the one the operator looked
// at expired and another node reserved since, and deletes nothing when no one holds it. With a
// lease it also refuses while a renewal of the holder's certificates may still restart its member.
// The node's own member must be one; the holder need not answer.
func (a *Agent) RestartUnlock(ctx context.Context, args RestartUnlockArgs) (RestartUnlocked, error) {
	if args.Holder == "" {
		return RestartUnlocked{}, refuse(ReasonOtherHolder, "name the holder of etcd's restart reservation that etcd-restart-lock shows")
	}
	var lease int64
	if args.Lease != "" {
		var err error
		if lease, err = strconv.ParseInt(args.Lease, 16, 64); err != nil || lease == 0 {
			return RestartUnlocked{}, refuse(ReasonOtherHolder, "the lease %q is no lease ID in hex, as etcd-restart-lock shows it", args.Lease)
		}
	}
	k := a.k
	cp, err := k.etcdMember()
	if err != nil {
		return RestartUnlocked{}, err
	}
	cli, err := k.dialEtcd(cp.cluster, cp.share)
	if err != nil {
		return RestartUnlocked{}, err
	}
	defer cli.Close()
	ctx, cancel := k.etcdRequest(ctx)
	defer cancel()
	deleted, holder, err := cli.Unreserve(ctx, etcdRestartKey, args.Holder, lease, etcdRestartMark)
	switch {
	case errors.Is(err, etcd.ErrMarked):
		return RestartUnlocked{}, refuse(ReasonOtherHolder, "%s is renewing its certificates, which restarts its etcd member; try again in %s at most, or leave out --lease if %s is lost", holder, etcdRestartTTL, holder)
	case err != nil:
		return RestartUnlocked{}, err
	case deleted:
		log.Printf("kubernetes: deleted etcd's restart reservation of %s", holder)
	case holder == args.Holder:
		return RestartUnlocked{}, refuse(ReasonOtherHolder, "%s holds etcd's restart reservation on another lease than %s; it reserved again", holder, args.Lease)
	case holder != "":
		return RestartUnlocked{}, refuse(ReasonOtherHolder, "%s holds etcd's restart reservation, not %s", holder, args.Holder)
	}
	return RestartUnlocked{Deleted: deleted, Holder: holder}, nil
}
