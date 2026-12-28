package rolestore

import (
	"errors"
	"maps"
	"sync"
	"time"
)

const trustSeen = 50 * time.Minute

var errOlder = errors.New("the leader names an older lease than this process has seen")

// SeenLeases is what one process has seen of the leases, over all its connections. A server that searches
// wrongly can name an older record of a key, or none, and says nothing of it.
//
// It forgets when the record of a group notes a later loss or restore, and after 50 minutes without a whole copy
// of the leases: the marker of a deletion ends after one hour, so a deletion can have been missed by then. A
// bucket that was made again without such a note ends nothing, since its empty leases would give every role away.
type SeenLeases struct {
	now func() time.Time

	mu       sync.Mutex
	keys     map[string]sight
	followed time.Time
	noted    []time.Time
}

// sight is the newest revision that was seen of a key, and the newest that looked good. It is refused from a read
// at the leader that gave an older one until the next one that did not.
type sight struct {
	newest, good         uint64
	deleted, goodDeleted bool
	refused              bool
}

// NewSeenLeases is the memory of a process that has seen no lease yet.
func NewSeenLeases(now func() time.Time) *SeenLeases {
	return &SeenLeases{now: now, keys: map[string]sight{}, followed: now()}
}

// ahead says that an answer of this revision, 0 for no record, is older than what was seen.
func (s sight) ahead(revision uint64) bool {
	return revision < s.newest && (revision > 0 || !s.deleted)
}

func (s *SeenLeases) of(key string) sight {
	if s == nil {
		return sight{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	return s.keys[key]
}

func (s *SeenLeases) all() (map[string]sight, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	return maps.Clone(s.keys), s.now()
}

func (s *SeenLeases) saw(key string, revision uint64, deleted, good bool) {
	if s == nil || revision == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetIfLate()
	seen := s.keys[key]
	seen.refused = false
	if revision > seen.newest {
		seen.newest, seen.deleted = revision, deleted
	}
	if good && revision > seen.good {
		seen.good, seen.goodDeleted = revision, deleted
	}
	s.keys[key] = seen
}

func (s *SeenLeases) refuse(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := s.keys[key]
	seen.refused = true
	s.keys[key] = seen
}

func (s *SeenLeases) followedAt(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.After(s.followed) {
		s.followed = at
	}
}

// note takes the losses and restores that the groups' records name, each in its own place. The first ones say
// nothing of what this process has seen before them.
func (s *SeenLeases) note(losses ...time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noted == nil {
		s.noted = losses
		return
	}
	for i, at := range losses {
		if at.After(s.noted[i]) {
			s.noted[i] = at
			clear(s.keys)
		}
	}
}

func (s *SeenLeases) forgetIfLate() {
	if now := s.now(); now.Sub(s.followed) > trustSeen {
		clear(s.keys)
		s.followed = now
	}
}
