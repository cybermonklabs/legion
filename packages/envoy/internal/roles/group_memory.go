package roles

import (
	"errors"
	"sync"
)

// ErrOlderGroup is the error of an answer that GroupMemory does not let anybody follow. For the roles of the
// group it is as if the record were missing: nobody serves them, and nobody says that nothing waits.
var ErrOlderGroup = errors.New("the leader names an older record of a group than this process has read, or none")

// GroupMemory is the newest good record of each group that one process has read at the leader, over all its
// connections. A server that searches wrongly can name an older record of a key, or none, and says nothing of
// it. Whoever follows that one gives the group back to the side that it has left. The zero value has read
// nothing.
type GroupMemory struct {
	mu   sync.Mutex
	read map[string]readGroup
}

type readGroup struct {
	revision uint64
	group    Group
}

// Ask is called before each request to the leader for key: another call can read a newer record meanwhile,
// and that makes no answer wrong that was asked for before. What it returns judges the answer, by the newest
// good text under the key and its revision, 0 for none. The answer is ErrOlderGroup if it is older than what
// was read before, unless it notes a later loss or a later restore: a person who makes the store again or
// sets it back notes that, and its revisions start anew. A text that DecodeGroup refuses is not remembered.
func (m *GroupMemory) Ask(key string) func(revision uint64, text []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.read[key]
	return func(revision uint64, text []byte) error {
		group, err := DecodeGroup(key, text)
		read := readGroup{revision, group}
		if revision < before.revision && (err != nil || !read.follows(before)) {
			return ErrOlderGroup
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if err == nil && read.follows(m.read[key]) {
			if m.read == nil {
				m.read = map[string]readGroup{}
			}
			m.read[key] = read
		}
		return nil
	}
}

func (r readGroup) follows(before readGroup) bool {
	return r.revision >= before.revision ||
		r.group.LeasesLostAt.After(before.group.LeasesLostAt) || r.group.RestoredAt.After(before.group.RestoredAt)
}
