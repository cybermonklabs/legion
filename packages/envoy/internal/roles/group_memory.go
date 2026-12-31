package roles

import (
	"errors"
	"sync"
)

// ErrOlderGroup is the error of an answer that GroupMemory does not let anybody follow. For the roles of the
// group it is as if the store had no record.
var ErrOlderGroup = errors.New("the leader names an older record of a group than this process has read, or none")

// GroupMemory is the newest good record of each group that one process has read at the leader of one store, over
// all its connections. A server that searches wrongly can name an older record of a key, or none, and says
// nothing of it. Whoever follows that one gives the group back to the side that it has left. The zero value has
// read nothing.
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
// sets it back notes that, and its revisions start anew. A record with a number is older if its number is lower,
// and any other if its revision is. A text that DecodeGroup refuses is not remembered.
func (m *GroupMemory) Ask(key string) func(revision uint64, text []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.read[key]
	return func(revision uint64, text []byte) error {
		group, err := DecodeGroup(key, text)
		read := readGroup{revision, group}
		if !read.follows(before) {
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
	switch {
	case r.group.notesMoreThan(before.group):
		return true
	case r.group.Number > 0:
		return r.group.Number >= before.group.Number
	}
	return r.revision >= before.revision
}

func (g Group) notesMoreThan(before Group) bool {
	return g.LeasesLostAt.After(before.LeasesLostAt) || g.RestoredAt.After(before.RestoredAt)
}

// JoinedMemory is the highest number of each group that one process has read in either store, over all its
// connections. Both stores can lose the newest record, and each then names an older one that GroupMemory cannot
// know from what it has read there. The zero value has read nothing.
type JoinedMemory struct {
	mu   sync.Mutex
	read map[string]Group
}

// Ask is called before both stores are asked for key, for the reason of GroupMemory.Ask. What it returns joins
// their answers as JoinGroup does. Nobody serves the group by a record with a lower number than one that was
// read before, unless it notes a later loss or a later restore.
func (m *JoinedMemory) Ask(key string) func(first, second GroupAnswer) JoinedGroup {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.read[key]
	return func(first, second GroupAnswer) JoinedGroup {
		joined := JoinGroup(first, second)
		follows := func(before Group) bool {
			return joined.Group.Number >= before.Number || joined.Group.notesMoreThan(before)
		}
		if joined.Group.Side != "" && !follows(before) {
			return JoinedGroup{}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		now := m.read[key]
		if joined.Group.Side != "" && follows(now) {
			now = joined.Group
		}
		now.Number = max(now.Number, first.Group.Number, second.Group.Number)
		if m.read == nil {
			m.read = map[string]Group{}
		}
		m.read[key] = now
		return joined
	}
}
