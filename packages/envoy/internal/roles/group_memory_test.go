package roles

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// leader is what the leader of one store says of a group at one read. cut is a store that fails after that.
type leader struct {
	said  GroupSaid
	group Group
	cut   bool
}

func (l leader) answer() GroupAnswer {
	answer := GroupAnswer{Said: l.said, Group: l.group}
	if l.cut && l.said != GroupNewer {
		answer.Said = GroupUnread
	}
	return answer
}

func (l leader) fails() leader { l.cut = true; return l }

func (l leader) String() string {
	name := [...]string{GroupAbsent: "none", GroupGood: shown(l.group), GroupSpoiled: "spoiled", GroupUnread: "-", GroupNewer: "newer"}[l.said]
	if l.cut {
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

// The rows are the orders of reads by which a process once followed a wrong record, or stopped for nothing.
func TestWhatAProcessFollowsOverSeveralReads(t *testing.T) {
	const listener, service = GroupListener, GroupService
	silent, none, spoiled, newer := leader{said: GroupUnread}, leader{}, leader{said: GroupSpoiled}, leader{said: GroupNewer}
	reviewer, tester := names("ACME.reviewer"), names("ACME.tester")
	type read struct {
		first, second leader
		want          string
	}
	for name, reads := range map[string][]read{
		"two values under one number, and then the first store is silent": {
			{gives(service, 8), gives(listener, 8), "contradicted"},
			{silent, gives(listener, 8), "contradicted"},
			{none, gives(listener, 8), "contradicted"},
			{silent, silent, "unread"},
			{gives(listener, 8), gives(listener, 8), "contradicted"},
			{gives(listener, 9), silent, "listener 9"},
		},
		"two values under one number, and then the second store is silent": {
			{gives(service, 8), gives(listener, 8), "contradicted"},
			{gives(service, 8), silent, "contradicted"},
			{gives(service, 8), none, "contradicted"},
			{gives(service, 8), gives(service, 8), "contradicted"},
			{silent, gives(service, 9), "service 9"},
		},
		"two records under one number, and one of them is remembered": {
			{gives(listener, 7), silent, "listener 7"},
			{gives(listener, 7), gives(service, 7), "contradicted"},
			{gives(listener, 7), silent, "contradicted"},
			{gives(service, 8), silent, "service 8"},
		},
		"two records under one number, and the other one answers alone": {
			{gives(listener, 7), silent, "listener 7"},
			{silent, gives(service, 7), "contradicted"},
			{gives(listener, 7), silent, "contradicted"},
			{gives(listener, 7), none, "contradicted"},
			{gives(service, 8), silent, "service 8"},
		},
		"a store is behind the other one": {
			{gives(service, 8), gives(listener, 7), "service 8"},
			{gives(service, 8), gives(listener, 7), "service 8"},
			{none, gives(service, 8), "service 8"},
			{gives(listener, 7), gives(service, 8), "service 8"},
			{gives(listener, 7), none, "older"},
			{none, none, "older"},
			{gives(listener, 7), silent, "unread"},
		},
		"a later release, whatever its number": {
			{gives(service, 8), gives(service, 8), "service 8"},
			{gives(service, 8), newer, "later_release"},
			{newer, none, "later_release"},
			{newer, newer, "later_release"},
			{newer, silent, "later_release"},
			{gives(service, 8), silent, "service 8"},
		},

		"two sides under one number, one after the other": {
			{gives(service, 5), silent, "service 5"},
			{silent, gives(listener, 5), "contradicted"},
			{gives(listener, 5), gives(listener, 5), "contradicted"},
			{gives(listener, 6), gives(listener, 5), "listener 6"},
		},
		"a start in one of two records under one number": {
			{gives(service, 5), silent, "service 5"},
			{silent, gives(service, 5, started(noon)), "contradicted"},
		},
		"a start with a loss, and then the same start without it": {
			{gives(service, 8, started(noon), lost(noon)), silent, "service 8 started lost"},
			{silent, gives(service, 8, started(noon)), "contradicted"},
		},
		"the other side under the same number, with a later loss": {
			{gives(service, 5), silent, "service 5"},
			{silent, gives(listener, 5, lost(noon)), "contradicted"},
		},
		"a loss that is noted under the old number": {
			{gives(listener, 7), gives(listener, 7), "listener 7"},
			{gives(listener, 7, lost(noon)), gives(listener, 7), "contradicted"},
			{gives(listener, 8, lost(noon)), gives(listener, 7), "listener 8 lost"},
		},

		"two lists of roles, and the store of the first fails": {
			{gives(service, 8, tester).fails(), silent, "unread"},
			{silent, gives(service, 8, reviewer), "contradicted"},
			{gives(service, 9, tester), gives(service, 8, reviewer), "service 9 ACME.tester"},
		},
		"two lists of roles, one alone and then both": {
			{silent, gives(service, 8, tester), "service 8 ACME.tester"},
			{gives(service, 8, reviewer), gives(service, 8, tester), "contradicted"},
			{silent, gives(service, 8, tester), "contradicted"},
		},
		"a list and no list": {
			{gives(listener, 5, reviewer), gives(listener, 5), "contradicted"},
			{silent, gives(listener, 5), "contradicted"},
		},

		"a store fails after it gave a higher number": {
			{gives(service, 8).fails(), gives(listener, 7), "unread"},
			{silent, gives(listener, 7), "unread"},
			{none, gives(listener, 7), "older"},
			{gives(service, 8), gives(listener, 7), "service 8"},
		},
		"a store fails after it gave the other side": {
			{gives(service, 7).fails(), gives(listener, 7), "contradicted"},
		},
		"a store fails after it gave what the other one has": {
			{gives(service, 7).fails(), gives(service, 7), "service 7"},
		},
		"a store fails after it gave a record of a later release": {
			{newer.fails(), gives(listener, 7), "later_release"},
			{silent, gives(listener, 7), "listener 7"},
		},
		"a store fails after it gave a higher number with a loss, and the other one has the loss too": {
			{gives(listener, 7, lost(noon)), gives(service, 9).fails(), "unread"},
			{silent, gives(listener, 7, lost(noon)), "unread"},
			{silent, gives(service, 9), "service 9"},
		},
		"one store alone fails after a higher number, and then names its older record": {
			{silent, gives(service, 9, lost(noon)).fails(), "unread"},
			{silent, gives(listener, 7, lost(noon)), "unread"},
			{silent, gives(service, 9, lost(noon)), "service 9 lost"},
		},

		"a lower number with a later loss": {
			{gives(service, 8), gives(listener, 7, lost(noon)), "service 8"},
			{gives(service, 8), silent, "service 8"},
			{silent, gives(listener, 7, lost(noon)), "unread"},
			{none, gives(listener, 7, lost(noon)), "older"},
		},
		"one store drops a loss, and then names its older record": {
			{gives(listener, 7, lost(noon)), silent, "listener 7 lost"},
			{gives(service, 8), silent, "service 8"},
			{gives(listener, 7, lost(noon)), none, "older"},
		},
		"a lower number with a later restore": {
			{gives(service, 8), gives(service, 8), "service 8"},
			{gives(listener, 1, restored(noon)).fails(), gives(listener, 7), "unread"},
			{gives(listener, 1, restored(noon)), gives(listener, 7), "older"},
			{gives(listener, 9, restored(noon)), gives(listener, 7), "listener 9 restored"},
		},
		"a restored record beside a later release, and then alone": {
			{gives(service, 8), gives(service, 8), "service 8"},
			{gives(listener, 1, restored(noon)), newer, "later_release"},
			{gives(listener, 1, restored(noon)), none, "older"},
		},
		"a restore that does not name the loss, and then the loss again": {
			{gives(service, 8, lost(noon)), gives(service, 8, lost(noon)), "service 8 lost"},
			{gives(service, 3, restored(later)), none, "older"},
			{none, gives(listener, 2, lost(noon)), "older"},
		},
		"an earlier loss after a later one": {
			{gives(service, 9), gives(service, 9), "service 9"},
			{gives(service, 1, lost(later)).fails(), silent, "unread"},
			{gives(listener, 2, lost(noon)), gives(listener, 2, lost(noon)), "older"},
		},
		"an older record with a loss beside the number that was read before": {
			{gives(service, 8), gives(listener, 7, lost(noon)), "service 8"},
			{gives(listener, 7, lost(noon)), gives(listener, 8), "contradicted"},
		},
		"a loss in one of two lower records that contradict each other": {
			{gives(service, 9), gives(service, 9), "service 9"},
			{gives(service, 8, lost(noon)), gives(listener, 8), "older"},
			{gives(service, 8, lost(noon)), none, "older"},
			{gives(service, 10), silent, "service 10"},
		},

		"a record without a number, which is a spoiled one": {
			{spoiled, gives(listener, 7, lost(noon)), "listener 7 lost"},
			{spoiled, none, "unread"},
			{spoiled, spoiled, "unread"},
			{none, gives(listener, 7, lost(noon)), "listener 7 lost"},
		},
		"both stores are set back": {
			{gives(service, 10), silent, "service 10"},
			{gives(listener, 4), gives(listener, 4), "older"},
		},
		"the other store has the same number, and the first is set back": {
			{gives(service, 8), silent, "service 8"},
			{gives(listener, 7), gives(listener, 8), "contradicted"},
		},
		"the first store moves the group, and is silent then": {
			{gives(listener, 7), gives(listener, 7), "listener 7"},
			{gives(service, 8), gives(listener, 7), "service 8"},
			{silent, gives(listener, 7), "unread"},
			{gives(service, 8), gives(listener, 7), "service 8"},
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
			"service 8", [2]GroupSaid{GroupGood, GroupGood}},
		"a lower number in one store, and nothing from the other": {
			[2]leader{gives(listener, 7), silent}, [2]leader{silent, gives(service, 8)}, [2]leader{gives(listener, 7), silent},
			"service 8", [2]GroupSaid{GroupGood, GroupUnread}},
		"no record": {
			[2]leader{none, none}, [2]leader{gives(service, 8), gives(service, 8)}, [2]leader{none, none},
			"service 8", [2]GroupSaid{GroupGood, GroupGood}},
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
			"contradicted", [2]GroupSaid{GroupGood, GroupAbsent}},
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
			if got.String() != c.want || [2]GroupSaid{got.Said[0].Said, got.Said[1].Said} != c.said {
				t.Errorf("the late answers are joined to %s, as %+v, want %s and %v", got, got.Said, c.want, c.said)
			}
			if got.Remembered != newest || memory.newest(bus.RoleGroupSmall).Number != newest {
				t.Errorf("then the number %d is remembered, want %d", got.Remembered, newest)
			}
		})
	}
}

// rule says what a process follows, by the rule of INFRA-7055 for the two stores and by nothing of the program: every
// record that it has read, in the order of the reads, decides. before was read until the call asked, and between by
// another call since then.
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
	counts := func(l leader) bool {
		late := (l.said == GroupGood || l.said == GroupAbsent) && l.group.Number >= top(before) && highest > top(own) &&
			slices.ContainsFunc(between, func(b leader) bool { return b.group.Number == highest && !b.cut })
		return !l.cut && (l.said == GroupGood && l.group.Number == highest || late)
	}
	hidden := func(l leader) bool { return l.cut || l.said == GroupUnread || l.said == GroupSpoiled }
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
// call that reads after it asked. Two sequences after which a process has read the same records and remembers the same
// go on as one.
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
	few := []leader{{said: GroupUnread}, {}, records[0], records[1], records[2], records[6], records[6].fails()}
	type process struct {
		newest newestGroup
		read   uint
		told   string
	}
	type state struct {
		newest          string
		whole, disputed bool
		read            uint
	}
	with := func(read uint, answers ...leader) uint {
		for _, l := range answers {
			for i, r := range records {
				if l.group.Number > 0 && r.group.Equal(l.group) {
					read |= 1 << i
				}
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
			if s := (state{shown(newest.Group), newest.whole, newest.disputed, read}); !known[s] {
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
