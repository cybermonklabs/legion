package roles

import (
	"slices"

	"github.com/sjawhar/envoy/rolelease"
)

// GroupSaid is what one of the two stores says of the record of a group.
type GroupSaid uint8

const (
	// GroupAbsent is a store without a record.
	GroupAbsent GroupSaid = iota
	GroupGood
	// GroupSpoiled is a store with values of the key of which none is a record.
	GroupSpoiled
	// GroupUnread is a store that gave no answer, or that failed after it gave one.
	GroupUnread
	// GroupOlder is a store whose answer is ErrOlderGroup.
	GroupOlder
	// GroupNewer is a store whose record is ErrNewerGroup.
	GroupNewer
)

// GroupAnswer is what one store says of a group. Group is its record, for GroupGood and GroupOlder, and empty for any
// other. Read is the record with the highest number that the same read gave, whatever the store said at its end.
type GroupAnswer struct {
	Said  GroupSaid
	Group Group
	Read  Group
}

// GroupStop is why nobody serves a group now, and empty if somebody does or its record says GroupMoving. Whoever asks
// about a role of a stopped group hears that he can try again.
type GroupStop string

const (
	// StopMissing says that neither store has a record, and that this process has read none.
	StopMissing GroupStop = "missing"
	// StopOlder says that both stores have a lower number than this process has read, or no record any more.
	StopOlder GroupStop = "older"
	// StopContradicted says that this process has read two records under the highest number. A record with a higher
	// one ends it.
	StopContradicted GroupStop = "contradicted"
	// StopNewer says that a later release wrote one of the records, which can say that the group has moved.
	StopNewer GroupStop = "later_release"
	// StopUnread says that no record counts, and that a store that is spoiled, failed or gave no answer can have the
	// one that does.
	StopUnread GroupStop = "unread"
)

// JoinedGroup is what both stores say of a group together. Group is the record that counts, and empty with a Stop.
// Whole says that both stores hold that record, or neither has one. GroupAsk.Join also gives Said, what each store
// said beside what this process has read, and Remembered, the highest number that it has read, 0 for none.
type JoinedGroup struct {
	Group      Group
	Stop       GroupStop
	Whole      bool
	Said       [2]GroupAnswer
	Remembered uint64
}

// JoinGroup says what counts of the answers of both stores. Each reader of the groups' records goes by it, so that
// the listener and the role service never both serve a role.
//
// The record with the higher number is the newer one, and nothing else orders two records. Two under one number count
// if they are the same. A store without a good record takes nothing from the other one, except by a record of a later
// release.
func JoinGroup(first, second GroupAnswer) JoinedGroup {
	a, b := first.Group, second.Group
	switch {
	case first.Said == GroupNewer || second.Said == GroupNewer:
		return JoinedGroup{Stop: StopNewer}
	case first.Said == GroupGood && second.Said == GroupGood && a.Number == b.Number:
		if !a.Equal(b) {
			return JoinedGroup{Stop: StopContradicted}
		}
		return JoinedGroup{Group: a, Whole: true}
	case first.Said == GroupGood && (second.Said != GroupGood || a.Number > b.Number):
		return JoinedGroup{Group: a}
	case second.Said == GroupGood:
		return JoinedGroup{Group: b}
	case first.hides() || second.hides():
		return JoinedGroup{Stop: StopUnread}
	case first.Said == GroupOlder || second.Said == GroupOlder:
		return JoinedGroup{Stop: StopOlder}
	}
	return JoinedGroup{Stop: StopMissing, Whole: true}
}

func (a GroupAnswer) hides() bool { return a.Said == GroupSpoiled || a.Said == GroupUnread }

// Equal says whether both records say the same, under one number.
func (g Group) Equal(other Group) bool {
	return g.Number == other.Number && g.Side == other.Side && g.From == other.From && g.StartedAt.Equal(other.StartedAt) &&
		g.LeasesLostAt.Equal(other.LeasesLostAt) && g.RestoredAt.Equal(other.RestoredAt) && slices.Equal(g.Roles, other.Roles) &&
		g.Goal == other.Goal && slices.Equal(g.Read, other.Read) && g.Place.Equal(other.Place)
}

// Note is what the rules of a move need of the record that counts, as JoinGroup or a reader of both stores gives it.
// A group on no side, or in a move that leaves none, has no record that counts, and the note has no Side then.
// atLeader says that both stores were asked for the decision that the note is for, and not that the process remembers
// their answer.
func (g Group) Note(atLeader bool) rolelease.GroupNote {
	note := rolelease.GroupNote{
		Side: rolelease.Side(g.Side), Unfinished: !g.StartedAt.IsZero(), Number: g.Number, Place: g.Place, AtLeader: atLeader,
	}
	if g.Side == GroupMoving {
		note.Side, note.Stopped = rolelease.Side(g.From), true
	}
	return note
}
