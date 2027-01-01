package rolestore

import (
	"bytes"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

const trustSeen = 50 * time.Minute

var errOlder = errors.New("the leader names an older lease than this process has seen")

// Seen is what one process has read at the leader or written, over all its connections: the newest good lease
// of each role, and the newest record of each group (roles.GroupMemory). A server that searches wrongly can name an
// older record of a key, or none, and says nothing of it. A deletion leaves nothing behind, so a lease that is not
// there any more has to show by itself that it may be gone (rolelease.Lease.MayBeGone). A lease of a later release
// counts as any other. Whether it may be gone, the last lease before it says that this release can decode.
//
// It forgets the leases when the record of a group notes a later loss or restore, and after 50 minutes without a
// whole copy of them: a role can have been released and its lease deleted by then. A bucket that is made again
// ends nothing by itself, since its empty leases would give every role away. What was asked for before it forgot
// says nothing after it.
type Seen struct {
	now    func() time.Time
	groups roles.GroupMemory

	groupsWritten atomic.Bool
	found         atomic.Bool
	unjudged      atomic.Int64

	mu       sync.Mutex
	round    uint64
	leases   map[string]sight
	losses   losses
	inSmall  map[string]bool
	followed time.Time
}

type sight struct {
	revision uint64
	value    []byte
	lease    rolelease.Lease
	refused  bool
	unread   bool
}

type losses struct{ small, rest, restored time.Time }

// NewSeen is the memory of a process that has seen nothing yet.
func NewSeen(now func() time.Time) *Seen {
	return &Seen{now: now, leases: map[string]sight{}, followed: now()}
}

func (s sight) is(l lease) bool {
	return !s.refused && s.revision == l.revision && bytes.Equal(s.value, l.value)
}

func (s *Seen) ask(key string) func(revision uint64, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	before, round := s.leases[key], s.round
	return func(revision uint64, value []byte) error {
		role, notRole := rolelease.ParseRole(key)
		lease, notDecoded := rolelease.DecodeLease(role, value)
		s.mu.Lock()
		defer s.mu.Unlock()
		if round != s.round {
			return nil
		}
		now := s.leases[key]
		if revision < before.revision && (revision > 0 || before.unread || !before.lease.MayBeGone(s.now(), s.lossOf(key))) {
			now.refused = true
			s.leases[key] = now
			return errOlder
		}
		switch {
		case now.revision > max(before.revision, revision):
		case revision == 0:
			delete(s.leases, key)
		case notRole == nil:
			if notDecoded != nil {
				lease = now.lease
			}
			s.leases[key] = sight{revision: revision, value: value, lease: lease, unread: notDecoded != nil && (now.revision == 0 || now.unread)}
		}
		return nil
	}
}

func (s *Seen) lostAt(key string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lossOf(key)
}

func (s *Seen) lossOf(key string) time.Time {
	if s.inSmall[key] {
		return s.losses.small
	}
	return s.losses.rest
}

func (s *Seen) all() (map[string]sight, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	return maps.Clone(s.leases), s.now()
}

func (s *Seen) followedAt(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.followed = rolelease.Latest(s.followed, at)
}

func (s *Seen) note(groups roleservice.Groups) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := losses{
		small:    rolelease.Latest(s.losses.small, groups.Small.LeasesLostAt),
		rest:     rolelease.Latest(s.losses.rest, groups.Rest.LeasesLostAt),
		restored: rolelease.Latest(s.losses.restored, rolelease.Latest(groups.Small.RestoredAt, groups.Rest.RestoredAt)),
	}
	if now != s.losses {
		s.forget()
	}
	s.losses, s.inSmall = now, groups.InSmall
}

func (s *Seen) forgetIfLate() {
	if now := s.now(); now.Sub(s.followed) > trustSeen {
		s.forget()
		s.followed = now
	}
}

func (s *Seen) forget() {
	clear(s.leases)
	s.round++
}
