package roles

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

const groupValueMax = 64 << 10

func copyID(n int) string { return fmt.Sprintf("%064x", n) }

func copyIDs(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = copyID(i)
	}
	return ids
}

func placed(number uint64, void ...string) func(*Group) {
	return func(g *Group) { g.Place = rolelease.Place{Number: number, At: noon, Void: void} }
}

func TestTheNoteOfAMoveReadsBackAsWritten(t *testing.T) {
	t.Parallel()
	const times = `"started_at":1798387200000,"leases_lost_at":null,"restored_at":null`
	for _, tc := range []struct {
		name, key, text string
		group           Group
	}{
		{"a start names its goal", bus.RoleGroupRest,
			`{"v":2,"side":"listener","from":null,` + times + `,"number":3,"goal":"service"}`,
			Group{Side: GroupListener, StartedAt: noon, Number: 3, Goal: GroupService}},
		{"a stop towards the service", bus.RoleGroupRest,
			`{"v":2,"side":"moving","from":"listener",` + times + `,"number":4,"goal":"service"}`,
			Group{Side: GroupMoving, From: GroupListener, StartedAt: noon, Number: 4, Goal: GroupService}},
		{"the service opened, with how far the log was read, and a place", bus.RoleGroupRest,
			`{"v":2,"side":"service","from":null,` + times + `,"number":5,"goal":"service","read":[812],"place":{"number":812,"at":1798387200000,"void":[]}}`,
			Group{Side: GroupService, StartedAt: noon, Number: 5, Goal: GroupService, Read: []uint64{812}, Place: rolelease.Place{Number: 812, At: noon, Void: []string{}}}},
		{"the listener opened, with how far each stream was read, and void copies", bus.RoleGroupSmall,
			`{"v":2,"side":"listener","from":null,` + times + `,"number":5,"roles":["ACME.reviewer"],"goal":"listener","read":[4,0,9,1],"place":{"number":812,"at":1798387200000,"void":["` + copyID(1) + `","` + copyID(0) + `"]}}`,
			Group{Side: GroupListener, StartedAt: noon, Number: 5, Roles: []string{"ACME.reviewer"}, Goal: GroupListener, Read: []uint64{4, 0, 9, 1},
				Place: rolelease.Place{Number: 812, At: noon, Void: []string{copyID(1), copyID(0)}}}},
		{"the place alone, after the move", bus.RoleGroupRest,
			`{"v":2,"side":"service","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"number":6,"place":{"number":812,"at":1798387200000,"void":[]}}`,
			Group{Side: GroupService, Number: 6, Place: rolelease.Place{Number: 812, At: noon, Void: []string{}}}},
		{"void copies beside another store without a place", bus.RoleGroupRest,
			`{"v":2,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"number":6,"place":{"number":0,"at":null,"void":["` + copyID(1) + `"]}}`,
			Group{Side: GroupListener, Number: 6, Place: rolelease.Place{Void: []string{copyID(1)}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if text, err := EncodeGroup(tc.key, tc.group); err != nil || string(text) != tc.text {
				t.Errorf("EncodeGroup = %s (%v), want %s", text, err, tc.text)
			}
			if group, err := DecodeGroup(tc.key, []byte(tc.text)); err != nil || !reflect.DeepEqual(group, tc.group) || !group.Equal(tc.group) {
				t.Errorf("DecodeGroup(%s) = %+v (%v), want %+v", tc.text, group, err, tc.group)
			}
			first := strings.Replace(tc.text, `"v":2`, `"v":1`, 1)
			if group, err := DecodeGroup(tc.key, []byte(first)); err == nil || errors.Is(err, ErrNewerGroup) {
				t.Errorf("DecodeGroup(%s) = %+v (%v), want a refusal: the first version has no such field", first, group, err)
			}
		})
	}
}

func TestANoteOfAMoveThatIsNotWholeIsRefused(t *testing.T) {
	t.Parallel()
	opened := func(change func(*Group)) Group {
		g := Group{Side: GroupListener, StartedAt: noon, Number: 5, Goal: GroupListener, Read: []uint64{4, 0, 9, 1}, Place: rolelease.Place{Number: 812, At: noon, Void: copyIDs(2)}}
		change(&g)
		return g
	}
	if _, err := EncodeGroup(bus.RoleGroupRest, opened(func(*Group) {})); err != nil {
		t.Fatalf("the note that each case changes is refused itself: %v", err)
	}
	for name, change := range map[string]func(*Group){
		"a goal without a start":              func(g *Group) { g.StartedAt, g.Read = time.Time{}, nil },
		"a goal that is no side":              func(g *Group) { g.Goal = GroupMoving },
		"a stop whose goal is what it leaves": func(g *Group) { g.Side, g.From = GroupMoving, GroupListener },
		"read without a goal":                 func(g *Group) { g.Goal = "" },
		"read without a start":                func(g *Group) { g.StartedAt, g.Goal = time.Time{}, "" },
		"nothing read that says so":           func(g *Group) { g.Read = []uint64{} },
		"one stream of role mail too few":     func(g *Group) { g.Read = g.Read[:3] },
		"four logs of the listener":           func(g *Group) { g.Goal = GroupService },
		"read above the largest number":       func(g *Group) { g.Read = []uint64{4, 0, 9, 1 << 53} },
		"a place without a time":              func(g *Group) { g.Place.At = time.Time{} },
		"a place without a number":            func(g *Group) { g.Place.Number = 0 },
		"a place above the largest number":    func(g *Group) { g.Place.Number = 1 << 53 },
		"a place in 1970":                     func(g *Group) { g.Place.At = time.UnixMilli(1798387200) },
		"a void copy without an id":           func(g *Group) { g.Place.Void = []string{""} },
		"a void copy with a short id":         func(g *Group) { g.Place.Void = []string{copyID(1)[1:]} },
		"a void copy with a long id":          func(g *Group) { g.Place.Void = []string{copyID(1) + "0"} },
		"a void copy in capital letters":      func(g *Group) { g.Place.Void = []string{strings.Repeat("A", 64)} },
		"a void copy twice":                   func(g *Group) { g.Place.Void = []string{copyID(1), copyID(2), copyID(1)} },
		"501 void copies":                     func(g *Group) { g.Place.Void = copyIDs(501) },
	} {
		if text, err := EncodeGroup(bus.RoleGroupRest, opened(change)); err == nil {
			t.Errorf("EncodeGroup of %s = %s, want a refusal", name, text)
		}
	}

	const whole = `{"v":2,"side":"service","from":null,"started_at":1798387200000,"leases_lost_at":null,"restored_at":null,"number":5,"goal":"service","read":[812],"place":{"number":812,"at":1798387200000,"void":[]}}`
	if _, err := DecodeGroup(bus.RoleGroupRest, []byte(whole)); err != nil {
		t.Fatalf("the text that each case changes is refused itself: %v", err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"the second version without a field of its own", `,"goal":"service","read":[812],"place":{"number":812,"at":1798387200000,"void":[]}`, ``},
		{"no goal that says so", `"goal":"service"`, `"goal":null`},
		{"an empty goal", `"goal":"service"`, `"goal":""`},
		{"nothing read that says so", `"read":[812]`, `"read":null`},
		{"an empty list of what was read", `"read":[812]`, `"read":[]`},
		{"no place that says so", `{"number":812,"at":1798387200000,"void":[]}`, `null`},
		{"an empty place", `{"number":812,"at":1798387200000,"void":[]}`, `{"number":0,"at":null,"void":[]}`},
		{"a place without its void copies", `,"void":[]`, ``},
		{"a place without a list of void copies", `"void":[]`, `"void":null`},
		{"a place with an unknown field", `"void":[]`, `"void":[],"note":"x"`},
	} {
		text := strings.Replace(whole, tc.old, tc.new, 1)
		if text == whole {
			t.Fatalf("%s: the whole text holds no %s", tc.name, tc.old)
		}
		if group, err := DecodeGroup(bus.RoleGroupRest, []byte(text)); err == nil || errors.Is(err, ErrNewerGroup) {
			t.Errorf("%s: DecodeGroup(%s) = %+v (%v), want a refusal", tc.name, text, group, err)
		}
	}
}

func TestTheLargestNoteFitsIntoItsStore(t *testing.T) {
	t.Parallel()
	longest := make([]string, 4000)
	for i := range longest {
		longest[i] = fmt.Sprintf("ACME.reviewer-%04d", i)
	}
	longest = longest[:sort.Search(len(longest), func(n int) bool {
		_, err := EncodeGroup(bus.RoleGroupSmall, Group{Side: GroupListener, Number: 1, Roles: longest[:n+1]})
		return err != nil
	})]
	if len(longest) < 1000 {
		t.Errorf("the list of the small group takes %d roles", len(longest))
	}
	for what, roles := range map[string][]string{
		"many roles": longest, "one long role": {"ACME." + strings.Repeat("r", len(strings.Join(longest, `","`))-len("ACME."))},
	} {
		text, err := EncodeGroup(bus.RoleGroupSmall, Group{
			Side: GroupMoving, From: GroupService, StartedAt: groupTimesTo, LeasesLostAt: groupTimesTo, RestoredAt: groupTimesTo, Number: groupNumberMax, Roles: roles,
			Goal: GroupListener, Read: []uint64{groupNumberMax, groupNumberMax, groupNumberMax, groupNumberMax},
			Place: rolelease.Place{Number: groupNumberMax, At: groupTimesTo, Void: copyIDs(500)},
		})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("%s: %d roles, %d bytes", what, len(roles), len(text))
		if len(text) >= groupValueMax-512 {
			t.Errorf("%s: the largest note has %d bytes, and leaves no room for its header in a store that takes %d", what, len(text), groupValueMax)
		}
	}
}

func TestTwoNotesUnderOneNumberCountOnlyIfTheySayTheSameOfAMove(t *testing.T) {
	t.Parallel()
	const service = GroupService
	one, two := copyID(1), copyID(2)
	goal := func(to GroupSide, read ...uint64) func(*Group) {
		return func(g *Group) { g.StartedAt, g.Goal, g.Read = noon, to, read }
	}
	placedAt := func(at time.Time) func(*Group) {
		return func(g *Group) { g.Place = rolelease.Place{Number: 100, At: at} }
	}
	contradicted := JoinedGroup{Stop: StopContradicted}
	for _, tc := range []struct {
		name          string
		first, second GroupAnswer
		want          JoinedGroup
	}{
		{"both alike", on(service, 5, goal(service, 7), placed(100, one)), on(service, 5, goal(service, 7), placed(100, one)), JoinedGroup{Group: on(service, 5, goal(service, 7), placed(100, one)).Group, Whole: true}},
		{"another number of the place", on(service, 5, placed(100)), on(service, 5, placed(90)), contradicted},
		{"another time of the place", on(service, 5, placedAt(noon)), on(service, 5, placedAt(later)), contradicted},
		{"another void copy", on(service, 5, placed(100, one)), on(service, 5, placed(100, two)), contradicted},
		{"the copy has no place", on(service, 5, placed(100)), on(service, 5), contradicted},
		{"two goals", on(service, 5, goal(service)), on(service, 5, goal(GroupListener)), contradicted},
		{"one says how far it has read", on(service, 5, goal(service, 7)), on(service, 5, goal(service)), contradicted},
		{"the higher number has the lower place", on(service, 5, placed(100, one)), on(service, 6, placed(90)), JoinedGroup{Group: on(service, 6, placed(90)).Group}},
		{"the higher number has no place", on(service, 6), on(service, 5, placed(90)), JoinedGroup{Group: on(service, 6).Group}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JoinGroup(tc.first, tc.second)
			if !got.Group.Equal(tc.want.Group) || !got.Group.Place.Equal(tc.want.Group.Place) || got.Whole != tc.want.Whole || got.Stop != tc.want.Stop {
				t.Errorf("JoinGroup = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWhatTheRulesHearOfBothStores(t *testing.T) {
	t.Parallel()
	place := rolelease.Place{Number: 100, At: noon}
	for _, tc := range []struct {
		name          string
		first, second GroupAnswer
		want          rolelease.GroupNote
	}{
		{"the listener serves", on(GroupListener, 5, placed(100)), on(GroupListener, 5, placed(100)), rolelease.GroupNote{Side: rolelease.SideListener, Number: 5, Place: place}},
		{"the service serves, and a move is not finished", on(GroupService, 5, started(noon)), GroupAnswer{Said: GroupUnread}, rolelease.GroupNote{Side: rolelease.SideService, Number: 5, Unfinished: true}},
		{"a stop that leaves the service", on(GroupService, 6, moves(GroupService)), on(GroupService, 5), rolelease.GroupNote{Side: rolelease.SideService, Stopped: true, Unfinished: true, Number: 6}},
		{"a later release wrote one", on(GroupService, 5), GroupAnswer{Said: GroupNewer}, rolelease.GroupNote{}},
		{"two sides under one number", on(GroupService, 5), on(GroupListener, 5), rolelease.GroupNote{}},
		{"neither has one", GroupAnswer{}, GroupAnswer{}, rolelease.GroupNote{}},
		{"a reader says that nobody serves", GroupAnswer{Said: GroupGood, Group: Group{Side: GroupMoving}}, GroupAnswer{}, rolelease.GroupNote{Stopped: true}},
	} {
		for _, atLeader := range []bool{false, true} {
			tc.want.AtLeader = atLeader
			if got := JoinGroup(tc.first, tc.second).Group.Note(atLeader); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
			}
		}
	}
}
