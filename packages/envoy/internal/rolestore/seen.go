package rolestore

import (
	"bytes"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

const trustSeen = 50 * time.Minute

var errOlder = errors.New("the leader names an older lease than this process has seen")

// SeenLeases is the newest good lease of each role that one process has read at the leader, over all its
// connections. A server that searches wrongly can name an older record of a key, or none, and says nothing of it.
// A deletion leaves nothing behind, so a lease that is not there any more has to show by itself that it may be
// gone (rolelease.Lease.MayBeGone). A lease that this release cannot decode is not remembered.
//
// It forgets when the record of a group notes a later loss or restore, and after 50 minutes without a whole copy of
// the leases: a role can have been released and its lease deleted by then. A bucket that is made again ends nothing
// by itself, since its empty leases would give every role away.
type SeenLeases struct {
	now func() time.Time

	mu       sync.Mutex
	leases   map[string]sight
	noted    bool
	losses   losses
	inSmall  map[string]bool
	followed time.Time
}

// sight is a lease as it was read. It is refused from a read at the leader that gave an older one until the next
// one that did not.
type sight struct {
	revision uint64
	value    []byte
	lease    rolelease.Lease
	refused  bool
}

// NewSeenLeases is the memory of a process that has seen no lease yet.
func NewSeenLeases(now func() time.Time) *SeenLeases {
	return &SeenLeases{now: now, leases: map[string]sight{}, followed: now()}
}

func (s sight) is(l lease) bool {
	return !s.refused && s.revision == l.revision && bytes.Equal(s.value, l.value)
}

func (s *SeenLeases) of(key string) sight {
	if s == nil {
		return sight{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	return s.leases[key]
}

func (s *SeenLeases) all() (map[string]sight, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	return maps.Clone(s.leases), s.now()
}

// older says whether an answer of the leader is older than what was seen before it was asked. The revision is that
// of the last good value, 0 for none.
func (s *SeenLeases) older(key string, seen sight, revision uint64) bool {
	if revision > 0 || seen.revision == 0 {
		return revision < seen.revision
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lostAt := s.losses.rest
	if s.inSmall[key] {
		lostAt = s.losses.small
	}
	return !seen.lease.MayBeGone(s.now(), lostAt)
}

// saw notes what the leader answered for a key after seen was asked for. A newer lease that came in between stays.
func (s *SeenLeases) saw(key string, seen sight, record roleservice.Record) {
	if s == nil {
		return
	}
	var read sight
	if role, err := rolelease.ParseRole(key); err == nil && record.Found {
		if lease, err := rolelease.DecodeLease(role, record.Value); err == nil {
			read = sight{revision: record.Revision, value: record.Value, lease: lease}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch now := s.leases[key]; {
	case now.revision > max(seen.revision, record.Revision):
	case read.revision > 0:
		s.leases[key] = read
	default:
		delete(s.leases, key)
	}
}

func (s *SeenLeases) refuse(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seen, there := s.leases[key]; there {
		seen.refused = true
		s.leases[key] = seen
	}
}

func (s *SeenLeases) followedAt(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.After(s.followed) {
		s.followed = at
	}
}

// losses are the last times that the groups' records note: when the leases of each group were lost, and when the
// stores of either were restored.
type losses struct{ small, rest, restored time.Time }

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// note takes the losses and restores of the groups' records. The first ones say nothing of what this process has
// seen before them.
func (s *SeenLeases) note(groups roleservice.Groups) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := losses{
		small:    latest(s.losses.small, groups.Small.LeasesLostAt),
		rest:     latest(s.losses.rest, groups.Rest.LeasesLostAt),
		restored: latest(s.losses.restored, latest(groups.Small.RestoredAt, groups.Rest.RestoredAt)),
	}
	if s.noted && now != s.losses {
		clear(s.leases)
	}
	s.noted, s.losses, s.inSmall = true, now, groups.InSmall
}

func (s *SeenLeases) forgetIfLate() {
	if now := s.now(); now.Sub(s.followed) > trustSeen {
		clear(s.leases)
		s.followed = now
	}
}
