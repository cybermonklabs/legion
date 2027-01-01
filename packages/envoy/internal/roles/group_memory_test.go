package roles

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// leader is what the leader of one store says of a group at one read. cut is a store that fails after that.
type leader struct {
	said     GroupSaid
	revision uint64
	group    Group
	cut      bool
}

func (l leader) text(t testing.TB) []byte {
	switch l.said {
	case GroupNewer:
		return []byte(`{"v":2,"side":"service"}`)
	case GroupGood:
		text, err := EncodeGroup(bus.RoleGroupRest, l.group)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	return nil
}

// answer is what a read makes of l, if the store said nothing newer before: older says whether it did.
func (l leader) answer(older bool) GroupAnswer {
	answer := GroupAnswer{Said: l.said, Revision: l.revision, Group: l.group}
	if older {
		answer.Said = GroupOlder
	}
	if l.cut {
		answer = answer.Cut()
	}
	return answer
}

func (l leader) judged() bool { return l.said != GroupSpoiled && l.said != GroupUnread }

func (l leader) String() string {
	name := [...]string{GroupAbsent: "none", GroupSpoiled: "spoiled", GroupUnread: "-", GroupNewer: "newer", GroupGood: ""}[l.said]
	if l.said == GroupGood {
		name = shown(l.group)
	}
	if l.revision > 0 {
		name += fmt.Sprintf("@%d", l.revision)
	}
	if l.cut {
		name += " cut"
	}
	return name
}

func shown(g Group) string {
	if g.Side == "" {
		return "nobody"
	}
	name := fmt.Sprintf("%s %d", g.Side, g.Number)
	for note, at := range map[string]time.Time{" started": g.StartedAt, " lost": g.LeasesLostAt} {
		if !at.IsZero() {
			name += note
		}
	}
	if !g.RestoredAt.IsZero() {
		name += " restored"
	}
	return name
}

// gives is a good record, at a revision that goes by its number.
func gives(side GroupSide, number uint64, change ...func(*Group)) leader {
	l := leader{said: GroupGood, revision: 10 + number, group: Group{Side: side, Number: number}}
	for _, c := range change {
		c(&l.group)
	}
	return l
}

func (l leader) at(revision uint64) leader { l.revision = revision; return l }
func (l leader) fails() leader             { l.cut = true; return l }

func TestWhatAProcessFollowsOverSeveralReads(t *testing.T) {
	const listener, service = GroupListener, GroupService
	silent, none, newer := leader{said: GroupUnread}, leader{}, leader{said: GroupNewer, revision: 1}
	type read struct {
		first, second leader
		want          string
	}
	for name, reads := range map[string][]read{
		"a later release writes into a store that was made again": {
			{gives(service, 8), gives(service, 8), "service 8"},
			{gives(service, 8), newer, "nobody"},
			{gives(service, 8), silent, "service 8"},
		},
		"a loss is read, then not, then with a lower number": {
			{gives(service, 8), gives(listener, 7, lost(noon)), "service 8 lost"},
			{gives(service, 8), silent, "service 8 lost"},
			{silent, gives(listener, 7, lost(noon)), "nobody"},
		},
		"one store drops a loss, and then names its older record": {
			{gives(listener, 7, lost(noon)), silent, "listener 7 lost"},
			{gives(service, 8), silent, "service 8 lost"},
			{gives(listener, 7, lost(noon)), silent, "nobody"},
		},
		"the same without numbers": {
			{gives(listener, 0, lost(noon)), silent, "listener 0 lost"},
			{gives(service, 0).at(11), silent, "service 0 lost"},
			{gives(listener, 0, lost(noon)), silent, "nobody"},
		},

		"two sides under one number, one after the other": {
			{gives(service, 5), silent, "service 5"},
			{silent, gives(listener, 5), "nobody"},
			{gives(listener, 5), gives(listener, 5), "listener 5"},
		},
		"two sides without a number, one after the other": {
			{gives(service, 0), silent, "service 0"},
			{silent, gives(listener, 0), "nobody"},
			{gives(listener, 0).at(11), gives(listener, 0), "listener 0"},
		},
		"the listener in the copy alone, after the service without a number": {
			{gives(service, 0), silent, "service 0"},
			{none, gives(listener, 5), "nobody"},
			{gives(service, 0), gives(service, 6), "service 6"},
		},
		"a start in one of two records under one number": {
			{gives(service, 5), silent, "service 5"},
			{silent, gives(service, 5, started(noon)), "nobody"},
		},
		"the other side with a later loss": {
			{gives(service, 5), silent, "service 5"},
			{silent, gives(listener, 5, lost(noon)), "listener 5 lost"},
			{silent, gives(listener, 5, lost(noon)), "listener 5 lost"},
		},
		"the other side at a later revision of one store": {
			{gives(service, 0), silent, "service 0"},
			{gives(listener, 0).at(11), silent, "listener 0"},
			{gives(service, 0), silent, "nobody"},
		},

		"a store fails after it gave a higher number": {
			{gives(service, 8).fails(), gives(listener, 7), "nobody"},
			{silent, gives(listener, 7), "nobody"},
			{gives(service, 8), gives(listener, 7), "service 8"},
		},
		"a store fails after it gave the other side": {
			{gives(service, 7).fails(), gives(listener, 7), "nobody"},
		},
		"a store fails after it gave a record of a later release": {
			{newer.fails(), gives(listener, 7), "nobody"},
			{silent, gives(listener, 7), "listener 7"},
		},
		"a store fails after it gave a later restore": {
			{gives(service, 8), gives(service, 8), "service 8"},
			{gives(listener, 1, restored(noon)).fails(), silent, "nobody"},
			{gives(listener, 1, restored(noon)), silent, "listener 1 restored"},
		},
		"a store fails after it gave a later restore, and the other one has none": {
			{gives(service, 8), gives(service, 8), "service 8"},
			{gives(listener, 1, restored(noon)).fails(), gives(listener, 7), "nobody"},
			{silent, gives(listener, 7), "nobody"},
			{silent, gives(service, 8), "service 8 restored"},
		},
		"a store fails after it gave a loss, and then names an older record with it": {
			{silent, gives(service, 9, lost(noon)).fails(), "nobody"},
			{silent, gives(listener, 7, lost(noon)), "nobody"},
			{silent, gives(service, 9, lost(noon)), "service 9 lost"},
		},

		"a restored record beside a higher number that is lower than before": {
			{silent, gives(service, 8), "service 8"},
			{gives(listener, 1, restored(noon)), gives(service, 7), "service 7 restored"},
			{gives(listener, 1, restored(noon)), gives(service, 7), "service 7 restored"},
			{silent, gives(service, 7), "service 7 restored"},
			{gives(listener, 1, restored(noon)), silent, "nobody"},
		},
		"a restore that does not name the loss, and then the loss again": {
			{gives(service, 8, lost(noon)), gives(service, 8, lost(noon)), "service 8 lost"},
			{gives(service, 3, restored(later)), silent, "service 3 lost restored"},
			{silent, gives(listener, 2, lost(noon)), "nobody"},
		},
		"a restored record that first stood beside a later release": {
			{gives(service, 8), gives(service, 8), "service 8"},
			{gives(listener, 1, restored(noon)), newer, "nobody"},
			{gives(listener, 1, restored(noon)), silent, "listener 1 restored"},
		},
		"a loss that the other store noted, in a record that is older than what this one said": {
			{gives(service, 8), gives(listener, 7, lost(noon)), "service 8 lost"},
			{gives(listener, 7, lost(noon)), gives(listener, 8), "nobody"},
		},
		"such a record without a number": {
			{gives(service, 0), gives(listener, 0, lost(noon)).at(1), "nobody"},
			{gives(listener, 0, lost(noon)).at(1), silent, "nobody"},
		},
		"a lower number than was read since the loss came": {
			{gives(service, 0), gives(listener, 7, lost(noon)), "nobody"},
			{silent, gives(listener, 8), "nobody"},
			{gives(listener, 7, lost(noon)), gives(service, 0).at(20), "nobody"},
			{silent, gives(listener, 8), "listener 8 lost"},
		},
		"a lower number with the loss of a read that was cut": {
			{gives(listener, 7, lost(noon)), gives(service, 9).fails(), "nobody"},
			{silent, gives(listener, 7, lost(noon)).at(1), "nobody"},
			{silent, gives(service, 9), "service 9 lost"},
		},
		"a loss by which nobody was served keeps the numbers": {
			{silent, gives(listener, 9), "listener 9"},
			{gives(service, 0), gives(listener, 7, lost(noon)), "nobody"},
			{gives(service, 8), gives(service, 8), "nobody"},
		},
		"a loss by which nobody was served, and then a record that has it": {
			{silent, gives(listener, 9), "listener 9"},
			{gives(service, 0), gives(listener, 7, lost(noon)), "nobody"},
			{gives(service, 8, lost(noon)), gives(service, 8, lost(noon)), "service 8 lost"},
		},
		"no number after one that came with the loss beside a later release": {
			{gives(listener, 7, lost(noon)), newer, "nobody"},
			{gives(listener, 0, lost(noon)), gives(listener, 0), "nobody"},
			{gives(listener, 7, lost(noon)), silent, "listener 7 lost"},
		},
		"one store is set back to an older record": {
			{silent, gives(service, 0), "service 0"},
			{gives(service, 0), gives(listener, 0).at(9), "service 0"},
		},
		"a loss in one of two records that contradict each other": {
			{gives(service, 9), gives(service, 9), "service 9"},
			{gives(service, 8, lost(noon)), gives(listener, 8), "nobody"},
			{gives(service, 8, lost(noon)), silent, "nobody"},
			{silent, gives(listener, 8), "nobody"},
			{gives(service, 10), silent, "service 10 lost"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var memory GroupMemory
			for i, r := range reads {
				join, answers := memory.Join(bus.RoleGroupRest), [2]GroupAnswer{}
				for store, l := range []leader{r.first, r.second} {
					answers[store] = l.answer(l.judged() && memory.Ask(store, bus.RoleGroupRest)(l.revision, l.text(t)) != nil)
				}
				if got := shown(join(answers[0], answers[1]).Group); got != r.want {
					t.Errorf("read %d, %s and %s: %s, want %s", i+1, r.first, r.second, got, r.want)
				}
			}
		})
	}
}

func TestALateAnswerLowersNothing(t *testing.T) {
	var memory GroupMemory
	read := func() func(first, second GroupAnswer) JoinedGroup { return memory.Join(bus.RoleGroupRest) }
	early := read()
	if got := read()(on(GroupService, 8, lost(noon)), on(GroupService, 8, lost(noon))); shown(got.Group) != "service 8 lost" {
		t.Fatalf("the first answers are joined to %+v", got)
	}
	for _, late := range []GroupAnswer{on(GroupListener, 7, lost(noon)), on(GroupListener, 0)} {
		if got := early(late, late); got.Group.Side != GroupListener {
			t.Errorf("answers that were asked for before are joined to %+v, want %+v", got, late.Group)
		}
		if got := read()(late, late); got.Group.Side != "" {
			t.Errorf("then an older record is followed: %+v", got)
		}
	}
}

// heard is what a process has heard after some reads, as the rules of the groups' records count it, which are in the
// specs of INFRA-7055 (rule 12) and INFRA-9913: the highest number since the group was last served by a later loss or
// restore, the highest since the latest one came, and what each store said last since then.
type heard struct {
	highest, since uint64
	read, served   notes
	last           [2]*leader
}

type notes struct{ lost, restored bool }

func notesOf(g Group) notes { return notes{!g.LeasesLostAt.IsZero(), !g.RestoredAt.IsZero()} }

func (n notes) and(other notes) notes {
	return notes{n.lost || other.lost, n.restored || other.restored}
}

func (l *leader) gives() bool { return l.group.Side != "" }

func (l *leader) whole() bool { return l.gives() && !l.cut }

func (h heard) older(i int, l *leader) bool {
	switch last := h.last[i]; {
	case last == nil, h.read.and(notesOf(l.group)) != h.read:
		return false
	case l.group.Number > 0:
		return l.group.Number < last.group.Number
	default:
		return l.revision < last.revision
	}
}

// breaks names the rule that an answer breaks, and gives what the process has heard with it. fresh is the answer of a
// process that has read nothing.
func (h heard) breaks(said [2]*leader, got, fresh Group) (string, heard) {
	next, serves, newer, anew := h, got.Side != "", false, false
	for _, l := range said {
		newer = newer || l.said == GroupNewer
		next.read = next.read.and(notesOf(l.group))
		anew = anew || l.whole() && h.served.and(notesOf(l.group)) != h.served
	}
	brings := next.read != h.read
	if brings {
		h.last, h.since = [2]*leader{}, 0
		next.last = h.last
	}
	old, whole := false, false
	for i, l := range said {
		whole = whole || l.whole()
		switch {
		case !l.gives():
		case h.older(i, l):
			old = true
		default:
			next.last[i] = l
		}
	}
	highest, lower := max(said[0].group.Number, said[1].group.Number), h.highest
	next.highest, next.since = max(h.highest, highest), max(h.since, highest)
	if anew {
		lower = h.since
	}
	if serves {
		next.served = next.read
		if anew {
			next.highest = next.since
		}
	}
	apart := next.last[0] != nil && next.last[1] != nil && JoinGroup(
		GroupAnswer{Said: GroupGood, Group: next.last[0].group}, GroupAnswer{Said: GroupGood, Group: next.last[1].group}).Group.Side == ""
	for _, last := range next.last {
		if last != nil {
			lower = max(lower, last.group.Number)
		}
	}
	switch cut := said[0].cut || said[1].cut; {
	case serves && newer:
		return "somebody serves beside a record of a later release", next
	case serves && !whole:
		return "somebody serves by no record", next
	case serves && got.Number < lower:
		return "a lower number is followed", next
	case serves && apart:
		return "two records are followed one after the other that nobody may follow at once", next
	case serves && notesOf(got) != next.read:
		return "the answer leaves out a loss or a restore that was read, or names one that was not", next
	case brings && !cut && (got.Side != fresh.Side || got.Number != fresh.Number || !got.StartedAt.Equal(fresh.StartedAt)):
		return "a read with a later loss or restore gives another answer than in a process that has read nothing, " + shown(fresh), next
	case !serves && whole && !newer && !apart && !cut && !old && highest >= lower:
		return "nobody serves, and no rule says so", next
	}
	return "", next
}

// TestEverySequenceOfReads tries each sequence of three reads of a few answers of each store. Two sequences after which
// a process has heard the same and remembers the same go on as one.
func TestEverySequenceOfReads(t *testing.T) {
	const listener, service = GroupListener, GroupService
	said := []*leader{}
	for _, l := range []leader{
		{said: GroupUnread}, {}, {said: GroupNewer, revision: 1}, leader{said: GroupNewer, revision: 1}.fails(),
		gives(listener, 0).at(4), gives(listener, 0).at(9), gives(listener, 7), gives(listener, 8),
		gives(service, 0).at(4), gives(service, 0).at(9), gives(service, 7), gives(service, 8),
		gives(listener, 0, lost(noon)).at(4), gives(listener, 7, lost(noon)), gives(service, 8, lost(noon)),
		gives(listener, 7, restored(noon)), gives(service, 8, started(noon)), gives(listener, 7).fails(), gives(service, 8).fails(), gives(service, 8, lost(noon)).fails(), gives(service, 0).at(9).fails(),
	} {
		said = append(said, &l)
	}
	type process struct {
		past  groupPast
		heard heard
		reads string
	}
	type store struct {
		revision, number uint64
		side             GroupSide
		started          bool
		notes            notes
	}
	of := func(s storePast) store {
		return store{s.revision, s.group.Number, s.group.Side, !s.group.StartedAt.IsZero(), notesOf(s.group)}
	}
	type number struct {
		highest uint64
		notes   notes
	}
	since := func(g Group) number { return number{g.Number, notesOf(g)} }
	type state struct {
		stores        [2]store
		noted, served number
		heard         heard
	}
	type asked struct {
		store store
		noted notes
		said  *leader
	}
	older := map[asked]bool{}
	answer := func(past groupPast, i int, l *leader) GroupAnswer {
		if l.said == GroupUnread {
			return l.answer(false)
		}
		ask := asked{of(past.stores[i]), notesOf(past.noted), l}
		is, known := older[ask]
		if !known {
			memory := GroupMemory{read: map[string]groupPast{bus.RoleGroupRest: past}}
			is = memory.Ask(i, bus.RoleGroupRest)(l.revision, l.text(t)) != nil
			older[ask] = is
		}
		return l.answer(is)
	}
	tried, broken, now := 0, map[string]string{}, []process{{}}
	breaks := func(rule, reads string) {
		if broken[rule] == "" {
			broken[rule] = reads
		}
	}
	for range 3 {
		next := map[state]process{}
		for _, p := range now {
			for _, first := range said {
				for _, second := range said {
					tried++
					past, joined := p.past.hears(answer(p.past, 0, first), answer(p.past, 1, second))
					_, fresh := groupPast{}.hears(answer(groupPast{}, 0, first), answer(groupPast{}, 1, second))
					rule, heard := p.heard.breaks([2]*leader{first, second}, joined.Group, fresh.Group)
					after := state{[2]store{of(past.stores[0]), of(past.stores[1])}, since(past.noted), since(past.served), heard}
					if _, known := next[after]; known && rule == "" {
						continue
					}
					reads := fmt.Sprintf("%s [%s | %s] %s;", p.reads, first, second, shown(joined.Group))
					if rule != "" {
						breaks(rule, reads)
						continue
					}
					next[after] = process{past, heard, reads}
				}
			}
		}
		now = slices.Collect(maps.Values(next))
		for _, p := range now {
			for _, side := range []GroupSide{listener, service} {
				if _, joined := p.past.hears(gives(side, 9).answer(false), GroupAnswer{Said: GroupUnread}); joined.Group.Side != side {
					breaks("then the highest number of all in the first store is not followed", p.reads)
				}
			}
		}
		t.Logf("%d reads were tried, and %d ways to go on are left", tried, len(now))
	}
	for rule, reads := range broken {
		t.Errorf("%s:%s", rule, strings.TrimSuffix(reads, ";"))
	}
}
