package marks_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

// newer is the name of a mark that is newer than the record, and earlier that of one from long before it.
const (
	newer   = "88888888888888888888888888888888"
	earlier = "99999999999999999999999999999999"
)

// scene is a record beside what there is while it is read. The record can be one that has come back from a backup. Then the
// rest is newer, and says nothing of what the record was at any time.
type scene struct {
	record marks.Agent
	// at is what the store holds under the key of the mark, and mail and roles are the marks that the two stored answers are
	// about, empty for none.
	at          look
	mail, roles string
	// isAsleep says that the runtime shows the agent suspended, and isHeld that the program keeps it so for maintenance.
	isAsleep, isHeld bool
	// isUnheard says that the agent can sleep under the mark that stands, as far as anybody has heard from it.
	isUnheard bool
}

func (s scene) String() string {
	return fmt.Sprintf("%+v\n    key %s, mail %.1s, roles %.1s, asleep %t, held %t, unheard %t", s.record, s.at.name, s.mail, s.roles, s.isAsleep, s.isHeld, s.isUnheard)
}

func (s scene) isStanding() bool {
	return s.at.found.Data != nil && s.at.mark.State != native.MarkStateEnded
}

// calm is a scene in which nothing is left to do.
func (s scene) isCalm() bool {
	return s.record.IsAtRest() && !s.isStanding() && s.mail == "" && s.roles == "" && (!s.isAsleep || s.record.IsDeleted)
}

// turn is what one part does. isBad says that it is no part of how a scene comes to rest: a failure, or something new.
type turn struct {
	name  string
	to    scene
	wrong string
	isBad bool
}

// stage makes the scenes.
type stage struct {
	t     *testing.T
	marks sync.Map
	none  map[string]marks.Found
	// resting holds the key of each scene that comes to rest.
	resting sync.Map
}

func newStage(t *testing.T) *stage {
	st := &stage{t: t, none: map[string]marks.Found{}}
	for _, id := range []string{idOf(1), idOf(2), idOf(3), idOf(4), idOf(5), idOf(6), newer, earlier} {
		st.none[id] = answerOf(t, native.AnswerStateWaits, id, 7)
	}
	return st
}

// mark is a value under the key of the mark, at the number of the present one.
func (st *stage) mark(state, id, reason string) look {
	name := strings.TrimSpace(id[:1] + " " + state + " " + reason)
	if at, isMade := st.marks.Load(name); isMade {
		return at.(look)
	}
	mark := native.Mark{State: state, ID: id, At: noon, Host: "h", Title: "t", Reason: reason}
	data, err := native.EncodeMark(mark)
	require.NoError(st.t, err)
	at := look{name, marks.Found{Data: data, Revision: 9}, mark}
	st.marks.Store(name, at)
	return at
}

func (st *stage) left(mail, roles string) marks.Left {
	return marks.Left{Mail: st.none[mail], Roles: st.none[roles]}
}

// writes puts an end or a mark of the owner's over what a look has found. It lands where that is what the key holds, and then the owner
// can fail to hear of it, or to note it.
func (st *stage) writes(s scene, at, value look, noted marks.Agent) (turns []turn) {
	if at.found.Revision != s.at.found.Revision || (at.found.Data == nil) != (s.at.found.Data == nil) {
		return []turn{{name: at.name + ": the store refuses " + value.name, to: s}}
	}
	wrong := ""
	switch isEnd := value.mark.State == native.MarkStateEnded; {
	case isEnd && s.isStanding() && s.isUnheard && !s.record.IsDeleted:
		wrong = "an end goes over a mark under which the agent can sleep"
	case isEnd && s.at.mark.State == native.MarkStateEnded && s.at.mark.ID != value.mark.ID && (s.mail == s.at.mark.ID || s.roles == s.at.mark.ID):
		wrong = "an end takes the place of one that an answer waits for"
	}
	landed := s
	landed.at = value
	done := landed
	done.record = noted
	return []turn{{value.name + " over " + at.name, done, wrong, false}, {value.name + " over " + at.name + ", and not noted", landed, wrong, true}}
}

// looks are the turns of the owner after one look at the key of the mark that finds at.
func (st *stage) looks(s scene, at look) (turns []turn) {
	is := s.record
	add := func(what string, record marks.Agent, change func(*scene)) {
		to := s
		if to.record = record; change != nil {
			change(&to)
		}
		turns = append(turns, turn{name: at.name + ": " + what, to: to})
	}
	seen := []marks.Left{st.left(s.mail, s.roles), st.left("", s.roles), st.left(s.mail, "")}
	acts := []marks.Act{is.JudgeMark(here, at.found, nil)}
	if act := is.JudgeMark(here, at.found, &at.found); act != acts[0] {
		acts = append(acts, act)
	}
	for _, act := range acts {
		switch act {
		case marks.ActAdopt:
			add("adopt", is.Adopts(at.found), func(to *scene) { to.isUnheard = true })
		case marks.ActAnswer:
			add("note", is.Ended(at.mark, st.unused(s)), nil)
		case marks.ActEnded:
			add("ended", is.Ended(at.mark, st.unused(s)).Start(), nil)
		case marks.ActMarked:
			add("marked", is.Marked().Start(), nil)
		case marks.ActMark:
			open := is
			if !is.HasOpenMark(here) {
				open = is.Opens(st.unused(s), here, noon)
			}
			s := s
			s.record = open
			turns = append(turns, st.writes(s, at, st.mark(native.MarkStateStands, open.OpenID, ""), open.Marked().Start())...)
		case marks.ActEnd:
			endings := []marks.Ending{is.OwnEnd(at.found, nil, nil)}
			if endings[0].Step == marks.EndNeedsAnswers {
				endings = []marks.Ending{is.OwnEnd(at.found, &seen[0], &seen[0])}
				for _, left := range seen {
					endings = append(endings, is.OwnEnd(at.found, &left, nil))
				}
				for _, left := range seen[1:] {
					if left.Equal(seen[0]) {
						continue
					}
					endings = append(endings, is.OwnEnd(at.found, &left, &seen[0]), is.OwnEnd(at.found, &seen[0], &left))
				}
			}
			for _, ending := range slices.Compact(endings) {
				switch ending.Step {
				case marks.EndOwes:
					add("owe the end that is there", is.Owes(ending.ID, true), nil)
				case marks.EndGoes:
					id := cmp.Or(ending.ID, st.unused(s))
					turns = append(turns, st.writes(s, at, st.mark(native.MarkStateEnded, id, ending.Reason), is.Over(id))...)
				}
			}
		case marks.ActClear, marks.ActNone:
			if act == marks.ActNone && !is.IsAtRest() {
				continue
			}
			clears := func(left marks.Left, before *marks.Left, isWhole bool) {
				if next, isChanged := is.Clears(at.found, left, before, isWhole, false); isChanged {
					add("clear", next, func(to *scene) { to.isUnheard = to.isUnheard || next.ReportID != is.ReportID })
				}
			}
			clears(seen[0], &seen[0], true)
			for _, left := range seen {
				clears(left, nil, true)
				clears(left, nil, false)
			}
		}
	}
	return turns
}

// unused is a mark that nothing in the scene names.
func (st *stage) unused(s scene) string {
	for n := range 6 {
		if id := idOf(n + 1); !knows(s.record, id) && s.at.mark.ID != id && s.mail != id && s.roles != id {
			return id
		}
	}
	st.t.Fatal("each name is in use")
	return ""
}

// others are the turns of the others: the program, the agent and the two services.
func (st *stage) others(s scene) (turns []turn) {
	is := s.record
	add := func(name string, change func(*scene)) *turn {
		to := s
		change(&to)
		turns = append(turns, turn{name: name, to: to})
		return &turns[len(turns)-1]
	}
	if s.isHeld {
		add("the maintenance is over", func(to *scene) { to.isHeld = false })
	}
	if s.isAsleep && !s.isHeld && !is.IsDeleted {
		if found := is.FoundSuspended(); is.State != marks.AgentStarting {
			add("the runtime shows it suspended", func(to *scene) { to.record = found })
		} else {
			add("the agent starts", func(to *scene) { to.isAsleep = false })
		}
	}
	if !s.isAsleep && is.ReportID != "" {
		add("the agent answers the record's question", func(to *scene) { to.record, to.isUnheard = is.ReportBack(is.ReportID), false })
	}
	if s.at.mark.State == native.MarkStateEnded {
		if s.mail == s.at.mark.ID {
			add("fan-out reads that end", func(to *scene) { to.mail = "" })
		}
		if s.roles == s.at.mark.ID {
			add("the role service reads that end", func(to *scene) { to.roles = "" })
		}
	}
	if id := s.at.mark.ID; s.at.mark.State == native.MarkStateStands {
		if s.mail == "" {
			add("fan-out answers the mark", func(to *scene) { to.mail = id }).isBad = true
		}
		add("the session ends", func(to *scene) { to.at = st.mark(native.MarkStateEnded, id, native.MarkEndSession) }).isBad = true
	}
	return turns
}

// isCompared reports whether the program compares the record with the runtime before anybody acts by it.
func (s scene) isCompared() bool {
	return s.isAsleep && !s.isHeld && !s.record.IsDeleted && s.record.State == marks.AgentRunning
}

func (st *stage) turns(s scene) []turn {
	turns := st.others(s)
	if s.isCompared() {
		return turns
	}
	turns = append(turns, st.looks(s, s.at)...)
	if s.at.found.Data != nil {
		turns = append(turns, st.looks(s, look{name: "no mark"})...)
	}
	older := st.mark(native.MarkStateStands, earlier, "")
	older.found.Revision, older.name = 2, "an earlier mark"
	return append(turns, st.looks(s, older)...)
}

// rests lets the scene go on with every part at work and each look finding what is there, and says whether it comes to rest.
func (st *stage) rests(s scene) (trace []string, isCalm bool) {
	s.isHeld = false
	var passed []string
	for range 80 {
		key := s.key()
		if _, isKnown := st.resting.Load(key); isKnown || s.isCalm() {
			for _, key := range passed {
				st.resting.Store(key, true)
			}
			return trace, true
		}
		passed = append(passed, key)
		turns := st.others(s)
		if !s.isCompared() {
			turns = append(turns, st.looks(s, s.at)...)
		}
		next := slices.IndexFunc(turns, func(next turn) bool { return !next.isBad && next.to.key() != key })
		if next < 0 {
			break
		}
		trace, s = append(trace, turns[next].name), turns[next].to
	}
	return append(trace, s.String()), false
}

// key tells two scenes apart, in which the marks are named by the order in which they come.
func (s scene) key() string {
	is := s.record
	left := marks.Left{Mail: is.Mail, Roles: is.Roles}
	by := map[string]string{"": "-", native.UndecodableMarkID: "0", newer: "n"}
	name := func(id string) string {
		if by[id] == "" {
			by[id] = string(rune('a' + len(by)))
		}
		return by[id]
	}
	key := make([]byte, 0, 96)
	for _, part := range []string{name(is.MarkID), name(is.OpenID), name(is.FoundID), name(left.MarkID()), is.MarkStore, is.OpenStore, is.MarkEndedAs, is.UnmarkedIn,
		s.at.mark.State, name(s.at.mark.ID), s.at.mark.Reason, name(s.mail), name(s.roles)} {
		key = append(append(key, part...), ' ')
	}
	key = append(key, byte('0'+int(is.State)), byte('0'+int(is.FoundNumber)))
	for _, is := range []bool{is.SuspendedAt.IsZero(), is.IsMarkOver, is.MayHaveAnswers, is.ReportID != "", is.IsDeleted, s.at.found.Data == nil, s.isAsleep, s.isHeld, s.isUnheard} {
		if is {
			key = append(key, '1')
		} else {
			key = append(key, '0')
		}
	}
	return string(key)
}

// plain is the record without what no turn of this search asks for: when and where its marks were set, and which end by somebody
// else it has noted. A value that nobody can decode has another number by now.
func plain(is marks.Agent) marks.Agent {
	is.OperatorEndedAt, is.SuspendedAt, is.MarkStore, is.UnmarkedIn = time.Time{}, time.Time{}, "", ""
	if is.OpenStore != "" {
		is.OpenStore = here
	}
	if is.MarkEndedAs != "" {
		is.MarkEndedAs = native.MarkEndSession
	}
	if is.FoundNumber != 0 {
		is.FoundNumber = 3
	}
	return is
}

func TestARecordFromABackupMeetsWhatIsNewer(t *testing.T) {
	t.Parallel()
	type back struct {
		name string
		from scene
	}
	st := newStage(t)
	unknown := look{name: "a value that nobody can decode", found: marks.Found{Data: later.Data, Revision: 9}}
	from, came := []scene{}, map[string]back{}
	begins := func(s scene) {
		if key := s.key(); came[key].name == "" {
			came[key] = back{"it begins", s}
			from = append(from, s)
		}
	}
	records, _ := recordsOf(t)
	for _, is := range records {
		if is.State != marks.AgentRunning && is.State != marks.AgentStarting {
			continue
		}
		is = plain(is)
		own := cmp.Or(is.EndID(), newer)
		keys := []look{{name: "no mark"}, unknown, st.mark(native.MarkStateStands, newer, ""), st.mark(native.MarkStateEnded, newer, native.MarkEndSession),
			st.mark(native.MarkStateEnded, newer, native.MarkEndResumed), st.mark(native.MarkStateStands, own, ""), st.mark(native.MarkStateEnded, own, native.MarkEndResumed)}
		for _, at := range keys {
			for _, mail := range []string{"", newer, own} {
				for _, roles := range []string{"", newer, own} {
					for _, sleeps := range [][2]bool{{false, false}, {true, false}, {true, true}} {
						s := scene{record: is, at: at, mail: mail, roles: roles, isAsleep: sleeps[0], isHeld: sleeps[1]}
						isReported := is.State == marks.AgentRunning && is.ReportID == "" && at.mark.ID != "" && (is.HasMark(at.mark.ID) || is.FoundID == at.mark.ID)
						s.isUnheard = s.isStanding() && !isReported
						begins(s)
					}
				}
			}
		}
	}
	begun := len(from)
	fails := func(what string, s scene, last string) {
		trace := []string{last}
		for at := s; came[at.key()].name != "it begins"; at = came[at.key()].from {
			trace = append(trace, came[at.key()].name)
			s = came[at.key()].from
		}
		slices.Reverse(trace)
		t.Fatalf("%s\nfrom %s\n  %s", what, s, strings.Join(trace, "\n  "))
	}
	for next := from; len(next) > 0; {
		all := make([][]turn, len(next))
		sideBySide(len(next), func(i int) {
			s := next[i]
			if trace, isCalm := st.rests(s); !isCalm {
				all[i] = []turn{{name: strings.Join(trace, "\n  "), wrong: "it does not come to rest"}}
				return
			}
			all[i] = st.turns(s)
		})
		var after []scene
		for i, s := range next {
			for _, turn := range all[i] {
				if turn.wrong != "" {
					fails(turn.wrong, s, turn.name)
				}
				if key := turn.to.key(); came[key].name == "" {
					came[key] = back{turn.name, s}
					after = append(after, turn.to)
				}
			}
		}
		next = after
	}
	require.Greater(t, len(came), begun)
	t.Logf("%d scenes, %d of them as a record comes back", len(came), begun)
}
