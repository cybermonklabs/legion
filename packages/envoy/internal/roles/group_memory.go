package roles

import (
	"errors"
	"fmt"
	"sync"
)

// ErrOlderGroup says that the leaders of both stores name an earlier record of a group than this process has
// read, or none. For the roles of the group it is as if there were no record: nobody serves them, and nobody says
// that nothing waits. The error holds the record that was read before.
var ErrOlderGroup = errors.New("the stores hold an earlier record of a group than this process has read, or none")

// GroupMemory is the latest record of each group that one process has read, over all its connections. A server
// that searches wrongly can name an older value of a key, or none, and says nothing of it. Whoever follows that
// one gives the group back to the side that it has left. The zero value has read nothing.
type GroupMemory struct {
	mu   sync.Mutex
	read map[string]Group
}

func (m *GroupMemory) of(key string) (seen *Group) {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if group, there := m.read[key]; there {
		return &group
	}
	return nil
}

func (m *GroupMemory) follow(key string, before *Group, group Group, found bool) error {
	if before != nil && (!found || !group.follows(*before)) {
		text, _ := EncodeGroup(key, *before)
		return fmt.Errorf("%w: %s", ErrOlderGroup, text)
	}
	if m == nil || !found {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if now, there := m.read[key]; !there || group.follows(now) {
		if m.read == nil {
			m.read = map[string]Group{}
		}
		m.read[key] = group
	}
	return nil
}

func (g Group) follows(before Group) bool {
	return g.Number >= before.Number || g.LeasesLostAt.After(before.LeasesLostAt) || g.RestoredAt.After(before.RestoredAt)
}
