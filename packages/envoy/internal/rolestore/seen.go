package rolestore

import (
	"maps"
	"sync"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
)

// Seen is what one process has read at the leader, over all its connections: the good values of the leases
// (SeenLeases), and the newest record of each group (roles.GroupMemory). A server that searches wrongly can name an
// older record of a key, or none, and says nothing of it. Its zero value has seen nothing.
type Seen struct {
	leases SeenLeases
	groups roles.GroupMemory

	groupsWritten atomic.Bool
	found         atomic.Bool
	unjudged      atomic.Int64
}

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
