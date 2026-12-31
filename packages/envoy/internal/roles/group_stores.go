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
	// GroupUnread is a store that gave no answer.
	GroupUnread
	// GroupOlder is a store whose answer is ErrOlderGroup.
	GroupOlder
	// GroupNewer is a store whose record is ErrNewerGroup.
	GroupNewer
)

// GroupAnswer is what one store says of a group. Group is set for GroupGood alone.
type GroupAnswer struct {
	Said  GroupSaid
	Group Group
}

// JoinedGroup is what both stores say of a group together. Group is the record that counts, and without a Side
// nobody serves the group. Whole says that both stores hold that record alike, or both none. Unread says that no
// record counts, and that a store can hold one that nobody can read.
type JoinedGroup struct {
	Group  Group
	Whole  bool
	Unread bool
}

// JoinGroup says what counts of the answers of both stores. Each reader of the groups' records has to ask it, so
// that the listener and the role service never both serve a role.
//
// Of two good records the one with the higher number counts, with the later loss and the later restore of both.
// A writer writes the first store first. So the first store's record counts where both have one number and one
// side, and no move is under way, with the lower place of both (rolelease.Place.Lower). Nobody serves the group
// where nobody can know which record is the later one: two with one number that differ otherwise, and a first one
// without a number beside another one with a number that says something else.
//
// A store without a good record takes nothing from the other one, except by a record of a later release: that
// one can say that the group has moved.
func JoinGroup(first, second GroupAnswer) JoinedGroup {
	switch {
	case first.Said == GroupNewer || second.Said == GroupNewer:
		return JoinedGroup{}
	case first.Said == GroupGood && second.Said == GroupGood:
		return joinRecords(first.Group, second.Group)
	case first.Said == GroupGood:
		return JoinedGroup{Group: first.Group}
	case second.Said == GroupGood:
		return JoinedGroup{Group: second.Group}
	}
	return JoinedGroup{
		Whole:  first.Said == GroupAbsent && second.Said == GroupAbsent,
		Unread: first.hides() || second.hides(),
	}
}

func (a GroupAnswer) hides() bool { return a.Said == GroupSpoiled || a.Said == GroupUnread }

func joinRecords(first, second Group) JoinedGroup {
	if first.Equal(second) {
		return JoinedGroup{Group: first, Whole: true}
	}
	lower, counts := second, first
	if second.Number > first.Number {
		lower, counts = first, second
	}
	oneNumber := lower.Number == counts.Number
	lower.Number = counts.Number
	switch alike := lower.Equal(counts); {
	case alike:
	case first.Number == 0 && second.Number > 0:
		return JoinedGroup{}
	case oneNumber && (first.Side != second.Side || !first.StartedAt.IsZero() || !second.StartedAt.IsZero()):
		return JoinedGroup{}
	}
	if oneNumber {
		counts.Place = first.Place.Lower(second.Place)
	}
	counts.LeasesLostAt = rolelease.Latest(first.LeasesLostAt, second.LeasesLostAt)
	counts.RestoredAt = rolelease.Latest(first.RestoredAt, second.RestoredAt)
	return JoinedGroup{Group: counts}
}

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
