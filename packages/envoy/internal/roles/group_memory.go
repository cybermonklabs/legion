package roles

import (
	"errors"
	"sync"
)

// ErrOlderGroup is the error of an answer with a lower number than one that this process had read before it asked, or
// with no record then. For the roles of the group it is as if the store had none.
var ErrOlderGroup = errors.New("the leader names an older record of a group than this process has read, or none")

// GroupMemory is, for each group, the record with the highest number that one process has read, from either store and
// over all its connections, and whether it has read another one under that number. A server that searches wrongly can
// name an older record of a key, or none, and says nothing of it, and both stores can lose the newest one. Whoever
// follows an older one gives the group back to the side that it has left. The zero value has read nothing.
type GroupMemory struct {
	mu   sync.Mutex
	read map[string]newestGroup
}

type newestGroup struct {
	Group
	goodAnswers int
	disputed    bool
}

func (m *GroupMemory) newest(key string) newestGroup {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.read[key]
}

func (m *GroupMemory) hears(key string, answer GroupAnswer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	newest := m.read[key]
	for _, read := range [2]Group{answer.Read, answer.Group} {
		if read.Number > newest.Number {
			newest = newestGroup{Group: read}
		}
		newest.disputed = newest.disputed || read.Number == newest.Number && !newest.Equal(read)
	}
	if newest.Number == 0 {
		return
	}
	if answer.Said == GroupGood && answer.Group.Number == newest.Number {
		newest.goodAnswers++
	}
	if m.read == nil {
		m.read = map[string]newestGroup{}
	}
	m.read[key] = newest
}

// GroupAsk is one read of a group in both stores.
type GroupAsk struct {
	memory *GroupMemory
	key    string
	before uint64
	said   [2]GroupAnswer
}

// Ask is called before the stores are asked. Another call can read a newer record until they answer. That makes no
// answer older, and the newer record stands in for it.
func (m *GroupMemory) Ask(key string) *GroupAsk {
	return &GroupAsk{memory: m, key: key, before: m.newest(key).Number}
}

// Hears takes what a store said, 0 for the first and 1 for the second, as soon as its read ends. From then on no read
// of this process follows a lower number, also if the store failed after it gave the record, or if nobody can follow
// that one.
func (a *GroupAsk) Hears(store int, answer GroupAnswer) {
	a.said[store] = answer
	a.memory.hears(a.key, answer)
}

// Join says what counts once both stores were heard. That is what JoinGroup says, but no record with a lower number
// than this process has read, nor one of two that it has read under one number.
func (a *GroupAsk) Join() JoinedGroup {
	newest, said := a.memory.newest(a.key), a.said
	byOthers := newest.goodAnswers
	for _, answer := range said {
		if answer.Said == GroupGood && answer.Group.Number == newest.Number {
			byOthers--
		}
	}
	late, highest := newest.Number > a.before && byOthers > 0, uint64(0)
	for i, answer := range said {
		switch {
		case answer.Said != GroupGood && answer.Said != GroupAbsent:
			continue
		case answer.Group.Number < a.before:
			said[i].Said = GroupOlder
			continue
		case late && answer.Group.Number < newest.Number:
			said[i] = GroupAnswer{Said: GroupGood, Group: newest.Group}
		}
		highest = max(highest, said[i].Group.Number)
	}
	joined := JoinGroup(said[0], said[1])
	switch {
	case joined.Stop == StopNewer || joined.Stop == StopUnread || joined.Stop == StopOlder:
	case highest < newest.Number:
		joined = JoinedGroup{Stop: StopUnread}
	case newest.disputed:
		joined = JoinedGroup{Stop: StopContradicted}
	}
	joined.Said, joined.Remembered = said, newest.Number
	return joined
}
