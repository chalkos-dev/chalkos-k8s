package node

// Membership is a control-plane node's state in etcd, as recorded by its markers in StateDir, which
// is on VAR.
type Membership int

const (
	// MembershipNone is a node that was never bootstrapped and never started joining.
	MembershipNone Membership = iota
	// MembershipJoining is a node that started joining the cluster and has not finished. It may
	// already be an etcd member.
	MembershipJoining
	// MembershipBootstrapped is an etcd member: a node that initialised etcd or finished joining.
	MembershipBootstrapped
	// MembershipLeft is a node that left etcd. It can join the cluster again only after a
	// reinstall.
	MembershipLeft
)

func (m Membership) String() string {
	switch m {
	case MembershipNone:
		return "none"
	case MembershipJoining:
		return "joining"
	case MembershipBootstrapped:
		return "bootstrapped"
	case MembershipLeft:
		return "left"
	}
	return "unknown"
}

// Leftovers are what an etcd membership leaves on the node in addition to its markers.
type Leftovers struct {
	// InitialCluster is set when the node recorded the initial cluster its etcd joins with.
	InitialCluster bool
	// Pinned is set when the node is pinned to the addresses etcd advertises.
	Pinned bool
	// EtcdData is set when etcd's data directory is not empty.
	EtcdData bool
	// EtcdDataMissing is set when etcd was initialised but its data directory is empty, for example
	// after /var/lib/etcd alone was emptied. A reset of VAR removes the marker with the data.
	EtcdDataMissing bool
}

// ReadMembership reads the node's membership from its markers, and what the membership left behind.
//   - The left marker takes precedence, because a leave writes it before it removes the others.
//   - The bootstrapped marker takes precedence over the joining one, because a join writes it
//     before it removes the joining marker.
func (s State) ReadMembership() (Membership, Leftovers, error) {
	var l Leftovers
	left, err := marked(s.LeftMarker())
	if err != nil {
		return MembershipNone, l, err
	}
	bootstrapped, err := marked(s.BootstrappedMarker())
	if err != nil {
		return MembershipNone, l, err
	}
	joining, err := marked(s.JoiningMarker())
	if err != nil {
		return MembershipNone, l, err
	}
	if l.InitialCluster, err = marked(s.EtcdInitialCluster()); err != nil {
		return MembershipNone, l, err
	}
	if l.Pinned, err = marked(s.Pin()); err != nil {
		return MembershipNone, l, err
	}
	if l.EtcdData, err = s.EtcdHasData(); err != nil {
		return MembershipNone, l, err
	}
	initialised, err := s.EtcdInitialised()
	if err != nil {
		return MembershipNone, l, err
	}
	l.EtcdDataMissing = initialised && !l.EtcdData
	switch {
	case left:
		return MembershipLeft, l, nil
	case bootstrapped:
		return MembershipBootstrapped, l, nil
	case joining:
		return MembershipJoining, l, nil
	}
	return MembershipNone, l, nil
}
