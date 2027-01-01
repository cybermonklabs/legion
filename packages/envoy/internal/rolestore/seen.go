package rolestore

import (
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
)

// Seen is what one process has read at the leader, over all its connections: the good values of the leases
// (SeenLeases), and the records of the groups (roles.GroupMemory). A server that searches wrongly can name an older
// record of a key, or none, and says nothing of it.
type Seen struct {
	now    func() time.Time
	leases SeenLeases
	groups roles.GroupMemory

	groupsWritten atomic.Bool
}

// judges is what Bucket.ask is for one of the stores of the groups' records.
func (s *Seen) judges(store int) func(key string) func(revision uint64, value []byte) error {
	return func(key string) func(uint64, []byte) error { return s.groups.Ask(store, key) }
}

// NewSeen is the memory of a process that has seen nothing yet.
func NewSeen(now func() time.Time) *Seen { return &Seen{now: now} }

// SeenLeases is which values of the leases one process has read at the leader and found good, over all its
// connections. Its zero value has seen none.
type SeenLeases struct {
	mu     sync.Mutex
	bucket string
	good   map[string]uint64
}

// saw notes a good value of key. bucket is the identity of the bucket: one that was made again counts its
// revisions anew.
func (s *SeenLeases) saw(bucket, key string, revision uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bucket != bucket || s.good == nil {
		s.bucket, s.good = bucket, map[string]uint64{}
	}
	s.good[key] = revision
}

func (s *SeenLeases) all(bucket string) map[string]uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bucket != bucket {
		return nil
	}
	return maps.Clone(s.good)
}

func (s *SeenLeases) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.good, key)
}
