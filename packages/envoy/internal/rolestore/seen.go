package rolestore

import (
	"maps"
	"sync"
)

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
