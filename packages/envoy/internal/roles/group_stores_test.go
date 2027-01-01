package roles

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var (
	noon  = time.UnixMilli(1798387200000).UTC()
	later = noon.Add(time.Hour)
)

func on(side GroupSide, number uint64, change ...func(*Group)) GroupAnswer {
	g := Group{Side: side, Number: number, Roles: []string{"ACME.reviewer"}}
	for _, c := range change {
		c(&g)
	}
	return GroupAnswer{Said: GroupGood, Group: g}
}

func lost(at time.Time) func(*Group)     { return func(g *Group) { g.LeasesLostAt = at } }
func restored(at time.Time) func(*Group) { return func(g *Group) { g.RestoredAt = at } }
func started(at time.Time) func(*Group)  { return func(g *Group) { g.StartedAt = at } }
func names(roles ...string) func(*Group) { return func(g *Group) { g.Roles = roles } }
func moves(from GroupSide) func(*Group) {
	return func(g *Group) { g.Side, g.From, g.StartedAt = GroupMoving, from, noon }
}

func TestWhatCountsOfBothStores(t *testing.T) {
	const listener, service = GroupListener, GroupService
	absent, spoiled, unread, older, newer := GroupAnswer{}, GroupAnswer{Said: GroupSpoiled}, GroupAnswer{Said: GroupUnread}, GroupAnswer{Said: GroupOlder}, GroupAnswer{Said: GroupNewer}
	counts := func(of GroupAnswer) JoinedGroup { return JoinedGroup{Group: of.Group} }
	whole := func(of GroupAnswer) JoinedGroup { return JoinedGroup{Group: of.Group, Whole: true} }
	nobody := JoinedGroup{}
	for _, tc := range []struct {
		name          string
		first, second GroupAnswer
		want          JoinedGroup
	}{
		{"both alike", on(service, 5), on(service, 5), whole(on(service, 5))},
		{"both alike without a number", on(service, 0), on(service, 0), whole(on(service, 0))},
		{"both alike in a move", on(service, 5, moves(listener)), on(service, 5, moves(listener)), whole(on(service, 5, moves(listener)))},

		{"the first has the higher number", on(service, 6, started(noon), names("ACME.tester")), on(listener, 5), counts(on(service, 6, started(noon), names("ACME.tester")))},
		{"the copy has the higher number", on(service, 5), on(service, 6, moves(service), names("ACME.tester")), counts(on(service, 6, moves(service), names("ACME.tester")))},
		{"the first alone has a number", on(service, 1), on(listener, 0), counts(on(service, 1))},
		{"the higher number alone differs", on(service, 5), on(service, 6), counts(on(service, 6))},

		{"the lower number has the later loss", on(service, 6, lost(noon)), on(listener, 5, lost(later)), counts(on(service, 6, lost(later)))},
		{"the lower number has the later restore", on(listener, 5, restored(later)), on(service, 6, lost(noon), restored(noon)), counts(on(service, 6, lost(noon), restored(later)))},
		{"each has one later time", on(service, 6, lost(later), restored(noon)), on(service, 5, lost(noon), restored(later)), counts(on(service, 6, lost(later), restored(later)))},

		{"the copy has none", on(service, 5), absent, counts(on(service, 5))},
		{"the copy is spoiled", on(service, 5), spoiled, counts(on(service, 5))},
		{"the copy is unread", on(service, 5), unread, counts(on(service, 5))},
		{"the copy is older", on(service, 5), older, counts(on(service, 5))},
		{"the first has none", absent, on(service, 5), counts(on(service, 5))},
		{"the first is spoiled", spoiled, on(service, 5), counts(on(service, 5))},
		{"the first is unread", unread, on(service, 5), counts(on(service, 5))},
		{"the first is older", older, on(service, 5), counts(on(service, 5))},

		{"a later release wrote the first", newer, on(service, 5), nobody},
		{"a later release wrote the copy", on(service, 5), newer, nobody},
		{"a later release wrote one, and the other is unread", newer, unread, nobody},

		{"one number and one side, with other roles", on(service, 5, names("ACME.tester")), on(service, 5), counts(on(service, 5, names("ACME.tester")))},
		{"one number and one side, with other times", on(service, 5, lost(noon)), on(service, 5, lost(later), restored(noon)), counts(on(service, 5, lost(later), restored(noon)))},
		{"no number and one side, and the first notes a loss", on(service, 0, lost(noon)), on(service, 0), counts(on(service, 0, lost(noon)))},
		{"no number and one side, and the copy notes a loss", on(service, 0), on(service, 0, lost(noon)), counts(on(service, 0, lost(noon)))},
		{"one number and two sides", on(service, 5), on(listener, 5), nobody},
		{"no number and two sides", on(service, 0), on(listener, 0), nobody},
		{"one number and one side, and the first began a move", on(service, 5, started(noon)), on(service, 5), nobody},
		{"one number and one side, and the copy began a move", on(service, 5), on(service, 5, started(noon)), nobody},
		{"one number in two moves", on(service, 5, moves(listener)), on(service, 5, moves(service)), nobody},

		{"the copy alone has a number, and another side", on(listener, 0), on(service, 5), counts(on(service, 5))},
		{"the copy alone has a number, and another time", on(service, 0, lost(noon)), on(service, 5), counts(on(service, 5, lost(noon)))},
		{"the copy alone has a number, and the first began a move", on(listener, 0, moves(listener)), on(service, 5), counts(on(service, 5))},
		{"the copy alone has a number and the listener, and the first another time", on(listener, 0, lost(noon)), on(listener, 5), counts(on(listener, 5, lost(noon)))},
		{"the copy alone has a number and the listener, and the first another side", on(service, 0), on(listener, 5), nobody},
		{"the copy alone has a number and the listener, and the first a start", on(listener, 0, started(noon)), on(listener, 5), nobody},
		{"the copy alone has a number, and says the same", on(service, 0), on(service, 5), counts(on(service, 5))},

		{"neither has one", absent, absent, JoinedGroup{Whole: true}},
		{"neither has one, and one is older", absent, older, nobody},
		{"both are older", older, older, nobody},
		{"both are unread", unread, unread, JoinedGroup{Unread: true}},
		{"both are spoiled", spoiled, spoiled, JoinedGroup{Unread: true}},
		{"one has none, and the other is unread", absent, unread, JoinedGroup{Unread: true}},
		{"one is spoiled, and the other is older", spoiled, older, JoinedGroup{Unread: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JoinGroup(tc.first, tc.second)
			if !got.Group.Equal(tc.want.Group) || got.Whole != tc.want.Whole || got.Unread != tc.want.Unread {
				t.Errorf("JoinGroup = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestALowerNumberThanBeforeIsFollowedOnlyWithALaterNote(t *testing.T) {
	seen := on(GroupService, 7, lost(noon), restored(noon))
	for _, tc := range []struct {
		name          string
		first, second GroupAnswer
		follows       bool
	}{
		{"the same", seen, seen, true},
		{"a higher one in one store", on(GroupListener, 8), GroupAnswer{}, true},
		{"a lower one in both", on(GroupListener, 6), on(GroupListener, 6), false},
		{"a lower one in one store", GroupAnswer{}, on(GroupListener, 6), false},
		{"none", on(GroupListener, 0), on(GroupListener, 0), false},
		{"a lower one with an earlier note", on(GroupListener, 6, lost(noon.Add(-time.Hour)), restored(noon)), GroupAnswer{}, false},
		{"a lower one with a later loss", on(GroupListener, 6, lost(later)), GroupAnswer{}, true},
		{"none with a later restore", GroupAnswer{}, on(GroupListener, 0, restored(later)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var memory GroupMemory
			asked := memory.Join(bus.RoleGroupRest)
			if got := memory.Join(bus.RoleGroupRest)(seen, seen); !got.Whole {
				t.Fatalf("the first answers are joined to %+v", got)
			}
			want := JoinGroup(tc.first, tc.second)
			if got := memory.Join(bus.RoleGroupSmall)(tc.first, tc.second); !got.Group.Equal(want.Group) {
				t.Errorf("the other group is judged by this one: %+v", got)
			}
			if got := asked(tc.first, tc.second); !got.Group.Equal(want.Group) {
				t.Errorf("answers that were asked for before the first ones came are joined to %+v, want %+v", got, want)
			}
			want.Group = want.Group.noting(seen.Group)
			if !tc.follows {
				want = JoinedGroup{}
			}
			if got := memory.Join(bus.RoleGroupRest)(tc.first, tc.second); !got.Group.Equal(want.Group) || got.Whole != want.Whole || got.Unread {
				t.Errorf("the answers are joined to %+v, want %+v", got, want)
			}
		})
	}
	t.Run("a number that nobody was served by", func(t *testing.T) {
		var memory GroupMemory
		if got := memory.Join(bus.RoleGroupRest)(on(GroupListener, 9), on(GroupService, 9)); got.Group.Side != "" {
			t.Fatalf("two sides under one number are joined to %+v", got)
		}
		if got := memory.Join(bus.RoleGroupRest)(on(GroupService, 8), on(GroupService, 8)); got.Group.Side != "" {
			t.Errorf("then a lower number is followed: %+v", got)
		}
	})
	t.Run("a lower number that was followed", func(t *testing.T) {
		var memory GroupMemory
		memory.Join(bus.RoleGroupRest)(seen, seen)
		back := on(GroupListener, 2, lost(later))
		for range 2 {
			if got := memory.Join(bus.RoleGroupRest)(back, back); !got.Group.Equal(back.Group.noting(seen.Group)) {
				t.Errorf("a lower number with a later loss is joined to %+v", got)
			}
		}
	})
}

func TestOneStoresMemoryGoesByTheNumberWhereARecordHasOne(t *testing.T) {
	for _, tc := range []struct {
		name     string
		revision uint64
		group    GroupAnswer
		older    bool
	}{
		{"the same number in a store that was made again", 1, on(GroupService, 7), false},
		{"a higher number in a store that was made again", 1, on(GroupListener, 8), false},
		{"a lower number at a later revision", 12, on(GroupListener, 6), true},
		{"a lower number with a later loss", 12, on(GroupListener, 6, lost(later)), false},
		{"no number at a later revision", 12, on(GroupListener, 0), false},
		{"no number at an earlier revision", 8, on(GroupListener, 0), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var memory GroupMemory
			say := func(revision uint64, said GroupAnswer) error {
				text, err := EncodeGroup(bus.RoleGroupSmall, said.Group)
				if err != nil {
					t.Fatal(err)
				}
				return hears(&memory, bus.RoleGroupSmall, revision, text)
			}
			if err := say(9, on(GroupService, 7)); err != nil {
				t.Fatalf("the first record is judged as %v", err)
			}
			if err := say(tc.revision, tc.group); (err != nil) != tc.older {
				t.Errorf("the record is judged as %v, want older: %t", err, tc.older)
			}
		})
	}
}
