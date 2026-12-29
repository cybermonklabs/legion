package rolestore

import (
	"bytes"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

const trustSeen = 50 * time.Minute

var errOlder = errors.New("the leader names an older lease than this process has seen")

// Seen is what one process has read at the leader or written, over all its connections: the newest good lease
// of each role, and the newest good record of each group (roles.GroupMemory). A server that searches wrongly can
// name an older record of a key, or none, and says nothing of it. A deletion leaves nothing behind, so a lease
// that is not there any more has to show by itself that it may be gone (rolelease.Lease.MayBeGone). A lease that
// this release cannot decode is not remembered, and takes nothing from what was seen before it.
//
// It forgets the leases when the record of a group notes a later loss or restore, and after 50 minutes without a
// whole copy of them: a role can have been released and its lease deleted by then. A bucket that is made again
// ends nothing by itself, since its empty leases would give every role away. What was asked for before it forgot
// says nothing after it.
type Seen struct {
	now    func() time.Time
	groups roles.GroupMemory

	mu       sync.Mutex
	round    uint64
	leases   map[string]sight
	noted    bool
	losses   losses
	inSmall  map[string]bool
	followed time.Time
}

type sight struct {
	round    uint64
	revision uint64
	value    []byte
	lease    rolelease.Lease
	refused  bool
}

// NewSeen is the memory of a process that has seen nothing yet.
func NewSeen(now func() time.Time) *Seen {
	return &Seen{now: now, leases: map[string]sight{}, followed: now()}
}

func (s sight) is(l lease) bool {
	return !s.refused && s.revision == l.revision && bytes.Equal(s.value, l.value)
}

func (s *Seen) of(key string) sight {
	if s == nil {
		return sight{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	seen := s.leases[key]
	seen.round = s.round
	return seen
}

func (s *Seen) all() (map[string]sight, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	return maps.Clone(s.leases), s.now()
}

func (s *Seen) older(key string, seen sight, revision uint64) bool {
	if seen.revision == 0 || revision >= seen.revision {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seen.round != s.round {
		return false
	}
	if revision > 0 {
		return true
	}
	lostAt := s.losses.rest
	if s.inSmall[key] {
		lostAt = s.losses.small
	}
	return !seen.lease.MayBeGone(s.now(), lostAt)
}

func (s *Seen) saw(key string, seen sight, record roleservice.Record) {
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
	case seen.round != s.round:
	case now.revision > max(seen.revision, record.Revision):
	case read.revision > 0:
		s.leases[key] = read
	case !record.Found:
		delete(s.leases, key)
	}
}

func (s *Seen) refuse(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seen, there := s.leases[key]; there {
		seen.refused = true
		s.leases[key] = seen
	}
}

func (s *Seen) followedAt(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.After(s.followed) {
		s.followed = at
	}
}

type losses struct{ small, rest, restored time.Time }

func (s *Seen) note(groups roleservice.Groups) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := losses{
		small:    rolelease.Latest(s.losses.small, groups.Small.LeasesLostAt),
		rest:     rolelease.Latest(s.losses.rest, groups.Rest.LeasesLostAt),
		restored: rolelease.Latest(s.losses.restored, rolelease.Latest(groups.Small.RestoredAt, groups.Rest.RestoredAt)),
	}
	if s.noted && now != s.losses {
		s.forget()
	}
	s.noted, s.losses, s.inSmall = true, now, groups.InSmall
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
