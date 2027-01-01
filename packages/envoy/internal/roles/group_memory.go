package roles

import (
	"errors"
	"sync"
)

// ErrOlderGroup is the error of an answer that is older than what its store said before. For the roles of the group
// it is as if the store had no record.
var ErrOlderGroup = errors.New("the leader names an older record of a group than this process has read, or none")

// GroupMemory is what one process has read of each group in both stores, over all its connections. A server that
// searches wrongly can name an older record of a key, or none, and says nothing of it, and both stores can lose
// the newest record. Whoever follows an older one gives the group back to the side that it has left. The zero
// value has read nothing.
type GroupMemory struct {
	mu   sync.Mutex
	read map[string]groupPast
}

// groupPast is what a process remembers of one group: the last good record of each store since the latest loss or
// restore was read. Of noted and served only the number and the times are set: the latest loss and restore that was
// read, and the latest by which anybody served the group, each with the highest number that was read since.
type groupPast struct {
	stores        [2]storePast
	noted, served Group
}

type storePast struct {
	revision uint64
	group    Group
}

func (m *GroupMemory) past(key string) groupPast {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.read[key]
}

// Ask is called before each request to the leader of a store for key, 0 for the first store and 1 for the second:
// another call can read a newer record meanwhile, and that makes no answer wrong that was asked for before. What
// it returns judges the answer, by the newest good text under the key and its revision, 0 for none. The answer is
// ErrOlderGroup if it is older than what the store said before, unless it notes a later loss or a later restore than
// was read: a person who makes the store again or sets it back notes that, and its revisions start anew. A record
// with a number is older if its number is lower, and any other if its revision is. A record of a later release is
// never older, since this release cannot know what it says.
func (m *GroupMemory) Ask(store int, key string) func(revision uint64, text []byte) error {
	past := m.past(key)
	return func(revision uint64, text []byte) error {
		group, err := DecodeGroup(key, text)
		if !errors.Is(err, ErrNewerGroup) && !past.allows(store, revision, group) {
			return ErrOlderGroup
		}
		return nil
	}
}

func (p groupPast) allows(store int, revision uint64, group Group) bool {
	switch last := p.stores[store]; {
	case group.notesMoreThan(p.noted):
		return true
	case group.Number > 0:
		return group.Number >= last.group.Number
	default:
		return revision >= last.revision
	}
}

func (g Group) notesMoreThan(before Group) bool {
	return g.LeasesLostAt.After(before.LeasesLostAt) || g.RestoredAt.After(before.RestoredAt)
}

// Join is called before both stores are asked for key, for the reason of Ask. What it returns joins their answers as
// JoinGroup does, and remembers them. Nobody serves the group by a lower number than one that was read before, and
// not by two records that JoinGroup refuses at once if they are read one after the other: a store that gives no
// record counts with the last one that it gave.
//
// A read that brings a later loss or restore starts anew, since both stores can lie lower then: it gives the answer of
// a process that has read nothing. But a record without that loss or restore still needs the old numbers until
// somebody has served the group by one that has it, and so does each record after a read that the store cut. Each
// answer has the latest loss and restore that were read.
func (m *GroupMemory) Join(key string) func(first, second GroupAnswer) JoinedGroup {
	before := m.past(key)
	return func(first, second GroupAnswer) JoinedGroup {
		_, joined := before.hears(first, second)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.read == nil {
			m.read = map[string]groupPast{}
		}
		m.read[key], _ = m.read[key].hears(first, second)
		return joined
	}
}

func (p groupPast) hears(first, second GroupAnswer) (groupPast, JoinedGroup) {
	said, anew, brings := [2]GroupAnswer{first, second}, false, false
	for _, a := range said {
		anew = anew || a.Said == GroupGood && a.Group.notesMoreThan(p.served)
		brings = brings || a.Group.notesMoreThan(p.noted)
	}
	if brings {
		p.stores, p.noted.Number = [2]storePast{}, 0
	}
	for i, a := range said {
		if brings && a.Said == GroupOlder && a.Group.Side != "" {
			said[i].Said = GroupGood
		}
		if a.Group.Side != "" && p.allows(i, a.Revision, a.Group) {
			p.stores[i] = storePast{a.Revision, a.Group}
		}
	}
	joined, highest := JoinGroup(said[0], said[1]), max(first.Group.Number, second.Group.Number)
	p.noted = p.noted.noting(first.Group).noting(second.Group)
	p.noted.Number = max(p.noted.Number, highest)
	floor := p.served.Number
	if anew {
		floor = p.noted.Number
	}
	serves := joined.Group.Side != "" && joined.Group.Number >= floor
	for i, a := range said {
		if last := p.stores[i].group; serves && a.Said != GroupGood && last.Side != "" {
			serves = joined.Group.countsBeside(last, said, i)
		}
	}
	switch {
	case serves:
		p.served = Group{Number: floor}.noting(p.noted)
		joined.Group = joined.Group.noting(p.noted)
	case joined.Group.Side != "":
		joined = JoinedGroup{}
	}
	p.served.Number = max(p.served.Number, highest)
	return p, joined
}

// countsBeside says whether g, the record of the other store, still counts if store i gives last. The times do not
// decide that.
func (g Group) countsBeside(last Group, said [2]GroupAnswer, i int) bool {
	last.LeasesLostAt, last.RestoredAt = g.LeasesLostAt, g.RestoredAt
	said[i] = GroupAnswer{Said: GroupGood, Group: last}
	counts := JoinGroup(said[0], said[1]).Group
	return counts.Side == g.Side && counts.Number == g.Number
}
