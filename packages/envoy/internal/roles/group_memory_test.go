package roles

import (
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type leader struct {
	said           GroupSaid
	group          Group
	failsAfterThat bool
}

func (l leader) answer() GroupAnswer {
	switch {
	case l.failsAfterThat && l.said != GroupNewer:
		return GroupAnswer{Said: GroupUnread, Read: l.group}
	case l.said == GroupGood:
		return GroupAnswer{Said: GroupGood, Group: l.group, Read: l.group}
	}
	return GroupAnswer{Said: l.said, Read: l.group}
}

func (l leader) fails() leader { l.failsAfterThat = true; return l }

func (l leader) String() string {
	name := [...]string{GroupAbsent: "none", GroupGood: shown(l.group), GroupSpoiled: "spoiled", GroupUnread: "-", GroupNewer: "newer"}[l.said]
	if l.failsAfterThat {
		name += " cut"
	}
	return name
}

func shown(g Group) string {
	name := fmt.Sprintf("%s %d", g.Side, g.Number)
	if !g.StartedAt.IsZero() {
		name += " started"
	}
	if !g.LeasesLostAt.IsZero() {
		name += " lost"
	}
	if !g.RestoredAt.IsZero() {
		name += " restored"
	}
	return strings.Join(append([]string{name}, g.Roles...), " ")
}

func (j JoinedGroup) String() string {
	if j.Stop != "" {
		return string(j.Stop)
	}
	return shown(j.Group)
}

func gives(side GroupSide, number uint64, change ...func(*Group)) leader {
	l := leader{said: GroupGood, group: Group{Side: side, Number: number}}
	for _, c := range change {
		c(&l.group)
	}
	return l
}

func (m *GroupMemory) reads(first, second leader) JoinedGroup {
	ask := m.Ask(bus.RoleGroupSmall)
	ask.Hears(0, first.answer())
	ask.Hears(1, second.answer())
	return ask.Join()
}

func TestWhatAProcessFollowsOverSeveralReads(t *testing.T) {
	const listener, service = GroupListener, GroupService
	silent, none, spoiled, newer := leader{said: GroupUnread}, leader{}, leader{said: GroupSpoiled}, leader{said: GroupNewer}
	reviewer, tester := names("ACME.reviewer"), names("ACME.tester")
	type read struct {
		first, second leader
		want          string
	}
	for name, reads := range map[string][]read{
		"both stores answer with two records under one number": {
			{gives(service, 8), gives(listener, 8), "contradicted"},
			{silent, gives(listener, 8), "contradicted"},
			{gives(service, 8), none, "contradicted"},
			{silent, silent, "unread"},
			{gives(listener, 8), gives(listener, 8), "contradicted"},
			{silent, gives(listener, 9), "listener 9"},
		},
		"both stores answer, and one of the two records is remembered": {
			{gives(listener, 7), silent, "listener 7"},
			{gives(listener, 7), gives(service, 7), "contradicted"},
			{gives(service, 8), silent, "service 8"},
		},
		"the other one of the two records answers alone, and then the remembered one": {
			{gives(listener, 7), silent, "listener 7"},
			{silent, gives(service, 7), "contradicted"},
			{gives(listener, 7), silent, "contradicted"},
			{gives(listener, 7), none, "contradicted"},
			{gives(service, 8), silent, "service 8"},
		},
		"two records under one number that name the same side": {
			{gives(listener, 7), gives(listener, 7), "listener 7"},
			{gives(listener, 7, lost(noon)), gives(listener, 7), "contradicted"},
			{gives(listener, 8, lost(noon)), gives(listener, 7), "listener 8 lost"},
			{silent, gives(listener, 8, lost(noon), started(noon)), "contradicted"},
			{silent, gives(listener, 9, tester), "listener 9 ACME.tester"},
			{gives(listener, 9, reviewer), silent, "contradicted"},
		},
		"a store is behind the other one": {
			{gives(service, 8), gives(listener, 7), "service 8"},
			{gives(listener, 7), gives(service, 8), "service 8"},
			{none, gives(service, 8), "service 8"},
			{gives(listener, 7), silent, "unread"},
			{gives(listener, 7), none, "older"},
			{none, none, "older"},
		},
		"a lower number with a later loss or restore": {
			{gives(service, 8), gives(listener, 7, lost(noon)), "service 8"},
			{none, gives(listener, 7, lost(noon)), "older"},
			{gives(listener, 7, restored(noon)), gives(listener, 6, restored(noon)), "older"},
		},
		"two records under one lower number": {
			{gives(service, 9), gives(service, 9), "service 9"},
			{gives(service, 8), gives(listener, 8), "older"},
			{gives(service, 9), silent, "service 9"},
		},
		"a later release, whatever its number": {
			{gives(service, 8), newer, "later_release"},
			{newer.fails(), gives(service, 8), "later_release"},
			{newer, silent, "later_release"},
			{gives(listener, 7), none, "older"},
			{gives(service, 8), silent, "service 8"},
		},
		"a store fails after it gave a higher number": {
			{gives(service, 8).fails(), gives(listener, 7), "unread"},
			{silent, gives(listener, 7), "unread"},
			{none, gives(listener, 7), "older"},
			{gives(service, 8), gives(listener, 7), "service 8"},
		},
		"a store fails after it gave another record under the number of the other one": {
			{gives(service, 7).fails(), gives(service, 7), "service 7"},
			{gives(listener, 7).fails(), gives(service, 7), "contradicted"},
		},
		"a store is spoiled": {
			{spoiled, none, "unread"},
			{spoiled, gives(listener, 7), "listener 7"},
			{spoiled, none, "unread"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var memory GroupMemory
			for i, r := range reads {
				if got := memory.reads(r.first, r.second).String(); got != r.want {
					t.Errorf("read %d, %s and %s: %s, want %s", i+1, r.first, r.second, got, r.want)
				}
			}
			if got := memory.Ask(bus.RoleGroupRest).Join(); got.Stop != StopMissing || got.Remembered != 0 {
				t.Errorf("the other group is judged by this one: %+v", got)
			}
		})
	}
}

// A call asks, and another one asks and hears both stores before the first one has its answers.
func TestALateAnswerIsNoOlderRecord(t *testing.T) {
	const listener, service = GroupListener, GroupService
	silent, none := leader{said: GroupUnread}, leader{}
	for name, c := range map[string]struct {
		before, between, late [2]leader
		want                  string
		said                  [2]GroupSaid
	}{
		"a lower number": {
			[2]leader{none, none}, [2]leader{gives(service, 8), silent}, [2]leader{gives(listener, 7), gives(listener, 7)},
			"service 8 in both", [2]GroupSaid{GroupGood, GroupGood}},
		"a lower number beside the newer one": {
			[2]leader{none, none}, [2]leader{gives(service, 8), gives(service, 8)}, [2]leader{gives(listener, 7), gives(service, 8)},
			"service 8 in both", [2]GroupSaid{GroupGood, GroupGood}},
		"a lower number, and the store with the newer one fails": {
			[2]leader{none, none}, [2]leader{gives(service, 8), gives(service, 8)}, [2]leader{gives(listener, 7), gives(service, 8).fails()},
			"service 8", [2]GroupSaid{GroupGood, GroupUnread}},
		"a lower number in one store, and nothing from the other": {
			[2]leader{gives(listener, 7), silent}, [2]leader{silent, gives(service, 8)}, [2]leader{gives(listener, 7), silent},
			"service 8", [2]GroupSaid{GroupGood, GroupUnread}},
		"no record": {
			[2]leader{none, none}, [2]leader{gives(service, 8), gives(service, 8)}, [2]leader{none, none},
			"service 8 in both", [2]GroupSaid{GroupGood, GroupGood}},
		"no answer": {
			[2]leader{none, none}, [2]leader{gives(service, 8), gives(service, 8)}, [2]leader{silent, silent},
			"unread", [2]GroupSaid{GroupUnread, GroupUnread}},
		"a number that was lower before the call asked": {
			[2]leader{gives(service, 8), silent}, [2]leader{gives(service, 9), silent}, [2]leader{gives(listener, 7), none},
			"older", [2]GroupSaid{GroupOlder, GroupOlder}},
		"a number below one whose store failed": {
			[2]leader{none, none}, [2]leader{gives(service, 9).fails(), silent}, [2]leader{gives(listener, 8), gives(listener, 8)},
			"unread", [2]GroupSaid{GroupGood, GroupGood}},
		"no record, and the store of the other call failed": {
			[2]leader{none, none}, [2]leader{gives(service, 9).fails(), silent}, [2]leader{none, none},
			"unread", [2]GroupSaid{GroupAbsent, GroupAbsent}},
		"a number below two records that contradict each other": {
			[2]leader{none, none}, [2]leader{gives(service, 8), gives(listener, 8)}, [2]leader{gives(listener, 7), none},
			"contradicted", [2]GroupSaid{GroupGood, GroupGood}},
		"another record under the same number": {
			[2]leader{none, none}, [2]leader{gives(service, 8), silent}, [2]leader{gives(listener, 8), none},
			"contradicted", [2]GroupSaid{GroupGood, GroupGood}},
		"the same number in two stores, and both calls are late": {
			[2]leader{gives(listener, 9), silent}, [2]leader{silent, gives(listener, 7, lost(noon))}, [2]leader{gives(listener, 7), silent},
			"unread", [2]GroupSaid{GroupOlder, GroupUnread}},
	} {
		t.Run(name, func(t *testing.T) {
			var memory GroupMemory
			memory.reads(c.before[0], c.before[1])
			late := memory.Ask(bus.RoleGroupSmall)
			newest := memory.reads(c.between[0], c.between[1]).Remembered
			late.Hears(0, c.late[0].answer())
			late.Hears(1, c.late[1].answer())
			got := late.Join()
			counts := got.String()
			if got.Whole {
				counts += " in both"
			}
			if counts != c.want || [2]GroupSaid{got.Said[0].Said, got.Said[1].Said} != c.said {
				t.Errorf("the late answers are joined to %s, as %+v, want %s and %v", counts, got.Said, c.want, c.said)
			}
			if got.Remembered != newest || memory.newest(bus.RoleGroupSmall).Number != newest {
				t.Errorf("then the number %d is remembered, want %d", got.Remembered, newest)
			}
		})
	}
}

// rule says what a process follows, by every record that it has read and by nothing of the program. before was read
// until the call asked, and between by another call since then.
func rule(before, between []leader, said [2]leader) string {
	top := func(all []leader) (number uint64) {
		for _, l := range all {
			number = max(number, l.group.Number)
		}
		return number
	}
	own := said[:]
	all := slices.Concat(before, between, own)
	highest := top(all)
	newer := highest > top(before) && slices.ContainsFunc(between, func(b leader) bool { return b.group.Number == highest && !b.failsAfterThat })
	counts := func(l leader) bool {
		late := newer && (l.said == GroupGood || l.said == GroupAbsent) && l.group.Number >= top(before)
		return !l.failsAfterThat && (l.said == GroupGood && l.group.Number == highest || late)
	}
	hidden := func(l leader) bool { return l.failsAfterThat || l.said == GroupUnread || l.said == GroupSpoiled }
	older := func(l leader) bool { return l.group.Number < top(before) }
	switch {
	case said[0].said == GroupNewer || said[1].said == GroupNewer:
		return "later_release"
	case counts(said[0]) || counts(said[1]):
		records := map[string]bool{}
		for _, l := range all {
			if l.group.Number == highest {
				records[shown(l.group)] = true
			}
		}
		if len(records) > 1 {
			return "contradicted"
		}
		return slices.Collect(maps.Keys(records))[0]
	case hidden(said[0]) || hidden(said[1]):
		return "unread"
	case highest == 0:
		return "missing"
	case older(said[0]) && older(said[1]):
		return "older"
	}
	return "unread"
}

// TestEverySequenceOfReads tries each sequence of reads of a few answers, however long, and each of them beside another
// call that reads after it asked. Two sequences go on as one after which a process remembers the same and has read the
// same records under the highest number, since the rule looks at no lower one.
func TestEverySequenceOfReads(t *testing.T) {
	const listener, service = GroupListener, GroupService
	records := []leader{
		gives(listener, 7), gives(service, 8), gives(listener, 8), gives(service, 8, names("ACME.tester")),
		gives(service, 8, lost(noon)), gives(GroupMoving, 9, moves(listener)), gives(service, 9),
	}
	said := []leader{{said: GroupUnread}, {}, {said: GroupSpoiled}, {said: GroupNewer}, leader{said: GroupNewer}.fails()}
	for _, l := range records {
		said = append(said, l, l.fails())
	}
	few := []leader{{said: GroupUnread}, {}, records[0], records[1], records[1].fails(), records[2], records[6], records[6].fails()}
	type process struct {
		newest newestGroup
		read   uint
		told   string
	}
	type state struct {
		newest             string
		followed, disputed bool
		read               uint
	}
	with := func(read uint, answers ...leader) uint {
		for _, l := range answers {
			for i, r := range records {
				if l.group.Number > 0 && r.group.Equal(l.group) {
					read |= 1 << i
				}
			}
		}
		for i, r := range records {
			if r.group.Number < records[max(bits.Len(read), 1)-1].group.Number {
				read &^= 1 << i
			}
		}
		return read
	}
	pastOf := func(read uint) (past []leader) {
		for i, r := range records {
			if read&(1<<i) != 0 {
				past = append(past, r)
			}
		}
		return past
	}
	memoryOf := func(p process) *GroupMemory {
		return &GroupMemory{read: map[string]newestGroup{bus.RoleGroupSmall: p.newest}}
	}
	tried, late := 0, 0
	known, next := map[state]bool{{newest: shown(Group{})}: true}, []process{{}}
	for len(next) > 0 {
		p := next[0]
		next = next[1:]
		past := pastOf(p.read)
		for _, answers := range pairs(said) {
			tried++
			memory := memoryOf(p)
			got := memory.reads(answers[0], answers[1])
			told := func() string { return fmt.Sprintf("%s [%s | %s] %s;", p.told, answers[0], answers[1], got) }
			if want := rule(past, nil, answers); got.String() != want {
				t.Fatalf("%s want %s", told(), want)
			}
			newest := memory.newest(bus.RoleGroupSmall)
			if got.Remembered != newest.Number {
				t.Fatalf("%s it says that it remembers %d, and remembers %d", told(), got.Remembered, newest.Number)
			}
			if out := memory.reads(gives(service, 10), answers[1]); answers[1].said != GroupNewer && out.String() != "service 10" {
				t.Fatalf("%s then a higher number in the first store alone is not followed: %s", told(), out)
			}
			read := with(p.read, answers[0], answers[1])
			if s := (state{shown(newest.Group), newest.goodAnswers > 0, newest.disputed, read}); !known[s] {
				known[s] = true
				next = append(next, process{newest, read, told()})
			}
		}
		for _, other := range pairs(few) {
			for _, own := range pairs(few) {
				late++
				memory := memoryOf(p)
				ask := memory.Ask(bus.RoleGroupSmall)
				memory.reads(other[0], other[1])
				ask.Hears(0, own[0].answer())
				ask.Hears(1, own[1].answer())
				if got, want := ask.Join().String(), rule(past, other[:], own); got != want {
					t.Fatalf("%s a call asks, another one reads %s and %s, and the first hears %s and %s: %s, want %s",
						p.told, other[0], other[1], own[0], own[1], got, want)
				}
			}
		}
	}
	t.Logf("%d reads and %d late ones were tried, after which a process can know %d different things", tried, late, len(known))
}

func pairs(of []leader) (all [][2]leader) {
	for _, first := range of {
		for _, second := range of {
			all = append(all, [2]leader{first, second})
		}
	}
	return all
}
