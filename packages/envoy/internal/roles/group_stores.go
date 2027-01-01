package roles

import (
	"slices"
	"time"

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
	// GroupUnread is a store that gave no answer, or none that is whole.
	GroupUnread
	// GroupOlder is a store whose answer is ErrOlderGroup.
	GroupOlder
	// GroupNewer is a store whose record is ErrNewerGroup.
	GroupNewer
)

// GroupAnswer is what one store says of a group. Group is its record, and Revision the one of that record. They are
// set for GroupGood, for GroupOlder if that is a good record too, and for GroupUnread if Cut left one.
type GroupAnswer struct {
	Said     GroupSaid
	Revision uint64
	Group    Group
}

// Cut is what is left of an answer whose store failed after it gave the record. Nobody can serve the group by that
// record, but no other answer may be older than it, and a record of a later release still stops the group. Its loss
// and its restore count for nothing: they would let a lower number in.
func (a GroupAnswer) Cut() GroupAnswer {
	switch a.Said {
	case GroupNewer:
		return a
	case GroupGood, GroupOlder:
		a.Group.LeasesLostAt, a.Group.RestoredAt = time.Time{}, time.Time{}
		return GroupAnswer{Said: GroupUnread, Revision: a.Revision, Group: a.Group}
	}
	return GroupAnswer{Said: GroupUnread}
}

// JoinedGroup is what both stores say of a group together. Group is the record that counts, and without a Side
// nobody serves the group. Whole says that both stores hold one record alike, or both none. Unread says that no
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
// side, and no move is under way. Nobody serves the group where nobody can know which record is the later one:
// two with one number that differ otherwise.
//
// A record without a number is older than each one with a number, so the second store's counts where it alone has
// one. Nobody serves the group if that one says GroupListener and the first store has another side or a start: the
// group can have left the listener since.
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
	case first.Number == 0 && second.Number > 0 && second.Side == GroupListener && (first.Side != GroupListener || !first.StartedAt.IsZero()):
		return JoinedGroup{}
	case oneNumber && (first.Side != second.Side || !first.StartedAt.IsZero() || !second.StartedAt.IsZero()):
		return JoinedGroup{}
	}
	return JoinedGroup{Group: counts.noting(lower)}
}

// noting is g with the later loss and the later restore of both.
func (g Group) noting(other Group) Group {
	g.LeasesLostAt = rolelease.Latest(g.LeasesLostAt, other.LeasesLostAt)
	g.RestoredAt = rolelease.Latest(g.RestoredAt, other.RestoredAt)
	return g
}

// Equal says whether both records say the same, under one number.
func (g Group) Equal(other Group) bool {
	return g.Number == other.Number && g.Side == other.Side && g.From == other.From && g.StartedAt.Equal(other.StartedAt) &&
		g.LeasesLostAt.Equal(other.LeasesLostAt) && g.RestoredAt.Equal(other.RestoredAt) && slices.Equal(g.Roles, other.Roles)
}
