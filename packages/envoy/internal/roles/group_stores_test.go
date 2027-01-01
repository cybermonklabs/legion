package roles

import (
	"testing"
	"time"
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
	stops := func(why GroupStop) JoinedGroup { return JoinedGroup{Stop: why} }
	for _, tc := range []struct {
		name          string
		first, second GroupAnswer
		want          JoinedGroup
	}{
		{"both alike", on(service, 5), on(service, 5), whole(on(service, 5))},
		{"both alike in a move", on(service, 5, moves(listener)), on(service, 5, moves(listener)), whole(on(service, 5, moves(listener)))},

		{"the first has the higher number", on(service, 6, started(noon), names("ACME.tester")), on(listener, 5), counts(on(service, 6, started(noon), names("ACME.tester")))},
		{"the copy has the higher number", on(service, 5), on(service, 6, moves(service), names("ACME.tester")), counts(on(service, 6, moves(service), names("ACME.tester")))},
		{"the higher number alone differs", on(service, 5), on(service, 6), counts(on(service, 6))},
		{"the lower number has the later loss", on(service, 6, lost(noon)), on(listener, 5, lost(later)), counts(on(service, 6, lost(noon)))},
		{"the lower number has the later restore", on(listener, 5, restored(later)), on(service, 6), counts(on(service, 6))},

		{"the copy has none", on(service, 5), absent, counts(on(service, 5))},
		{"the copy is spoiled", on(service, 5), spoiled, counts(on(service, 5))},
		{"the copy is unread", on(service, 5), unread, counts(on(service, 5))},
		{"the copy is older", on(service, 5), older, counts(on(service, 5))},
		{"the first has none", absent, on(service, 5), counts(on(service, 5))},
		{"the first is spoiled", spoiled, on(service, 5), counts(on(service, 5))},
		{"the first is unread", unread, on(service, 5), counts(on(service, 5))},
		{"the first is older", older, on(service, 5), counts(on(service, 5))},

		{"a later release wrote the first", newer, on(service, 5), stops(StopNewer)},
		{"a later release wrote the copy", on(service, 5), newer, stops(StopNewer)},
		{"a later release wrote one, and the other is unread", newer, unread, stops(StopNewer)},

		{"one number and two sides", on(service, 5), on(listener, 5), stops(StopContradicted)},
		{"one number and other roles", on(service, 5, names("ACME.tester")), on(service, 5), stops(StopContradicted)},
		{"one number and another loss", on(service, 5, lost(noon)), on(service, 5, lost(later)), stops(StopContradicted)},
		{"one number and another restore", on(service, 5), on(service, 5, restored(noon)), stops(StopContradicted)},
		{"one number, and the first began a move", on(service, 5, started(noon)), on(service, 5), stops(StopContradicted)},
		{"one number, and the copy began a move", on(service, 5), on(service, 5, started(noon)), stops(StopContradicted)},
		{"one number in two moves", on(service, 5, moves(listener)), on(service, 5, moves(service)), stops(StopContradicted)},

		{"neither has one", absent, absent, JoinedGroup{Stop: StopMissing, Whole: true}},
		{"neither has one, and one is older", absent, older, stops(StopOlder)},
		{"both are older", older, older, stops(StopOlder)},
		{"both are unread", unread, unread, stops(StopUnread)},
		{"both are spoiled", spoiled, spoiled, stops(StopUnread)},
		{"one has none, and the other is unread", absent, unread, stops(StopUnread)},
		{"one has none, and the other is spoiled", spoiled, absent, stops(StopUnread)},
		{"one is spoiled, and the other is older", spoiled, older, stops(StopUnread)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JoinGroup(tc.first, tc.second)
			if !got.Group.Equal(tc.want.Group) || got.Whole != tc.want.Whole || got.Stop != tc.want.Stop {
				t.Errorf("JoinGroup = %+v, want %+v", got, tc.want)
			}
		})
	}
}
