package marks_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

const (
	names = 6
	gone  = "a store that was lost"
)

// truth is what has happened to an agent, whatever its record says of it.
type truth struct {
	// isAsleep says that the runtime has suspended the agent. A record that came back from a backup does not say so.
	isAsleep bool
	// canStand says that a mark of which the record has known may stand in the store: one was sent, or found, and no end of
	// the owner's own has been taken since. canBeAnswered says that an answer may be left to such a mark: no two looks have
	// found none since.
	canStand, canBeAnswered bool
	// isMarkSeen says that the record's mark was found standing in the store that is there, isOpenFirst that its open mark is
	// the only one of a suspend, and isUnheard that the agent has not reported back since a mark was found that the record
	// did not name.
	isMarkSeen, isOpenFirst, isUnheard bool
	// isEndTaken says that the store has taken the owner's own end of the record's mark since it was owed last.
	isEndTaken bool
	// isRefused says that the store has refused a mark for good, and isEnded that somebody else has ended this suspend: an
	// operator ends whatever suspend there is until the owner has answered.
	isRefused, isEnded bool
	// isOperatorOwed says that an operator has ended a mark, and the store has taken no end with a reason of the owner's own since.
	isOperatorOwed bool
	// answered is the time of the last end by an operator that the owner has answered.
	answered time.Time
}

type place struct {
	record marks.Agent
	truth  truth
	// sleptOn is the mark on whose answers the record has frozen the agent.
	sleptOn string
}

// key tells two states apart.
func (p place) key() string {
	is, now := p.record, p.truth
	key := make([]byte, 0, 64)
	for _, word := range []string{is.MarkID, is.MarkStore, is.OpenID, is.OpenStore, is.UnmarkedIn, is.MarkEndedAs, is.FoundID, is.ReportID, p.sleptOn} {
		key = append(key, word[:min(len(word), 2)]...)
		key = append(key, '/')
	}
	for _, owed := range is.OwedEnds {
		key = append(append(key, owed.ID[:2]...), owed.As[0], '/')
	}
	for _, at := range []time.Time{is.SuspendedAt, is.OperatorEndedAt, now.answered} {
		key = append(key, byte('0'+at.Hour()))
	}
	key = append(key, byte('0'+int(is.State)))
	for _, is := range []bool{is.Mail.Data != nil, is.Roles.Data != nil, is.IsMarkOver, is.MayHaveAnswers, is.RestID != "", is.IsDeleted, now.isAsleep, now.canStand,
		now.canBeAnswered, now.isMarkSeen, now.isOpenFirst, now.isUnheard, now.isEndTaken, now.isRefused, now.isEnded, now.isOperatorOwed} {
		if is {
			key = append(key, '1')
		} else {
			key = append(key, '0')
		}
	}
	return string(key)
}

// move is a step that a record allows, whatever the truth is. wrong says what it does that no step may do.
type move struct {
	name  string
	to    marks.Agent
	needs func(truth) bool
	does  func(*truth)
	wrong func(truth) string
	// named is to with its names given anew. Of two moves with one effect, the search needs one: effect names it, where it is set.
	named  place
	effect string
}

type step struct {
	name  string
	to    place
	wrong string
}

type look struct {
	name  string
	found marks.Found
	mark  native.Mark
}

// walk searches the states that an owner's record can reach by the changes of marks.Agent, with the looks, refusals, reports
// and calls of the program below in any order. It applies an act as the loop of marks/markowner does, which has tests of
// its own.
//
// The search ends since the names are given anew after each step: a record names four marks at most and one question, and
// each store but the present one is one that was lost. The record can owe any number of ends by somebody else, and each change
// has to keep them, whatever they are. So the search goes on without them, and tries every change of each record that it comes to
// once more with one that is owed. That holds as long as marks.Agent compares ids and stores for being
// the same alone. A look can find any mark, so it also finds each one that was forgotten.
//
// A record can come back from a backup at any step, beside an agent that sleeps or works by now and whatever a look finds.
// Then it owes nothing for what it has never known. The program compares it with the runtime before it hands it out, as
// markowner.Records asks: no act follows from a record that says that the agent runs while that agent sleeps.
type walk struct {
	marks, answers []look
	// none are the answers "nothing waits" to each mark.
	none map[string]marks.Found
	// known holds the moves of each record, by its key.
	known sync.Map
	// tried holds the key of each record whose changes were tried with one more end that is owed.
	tried sync.Map
}

func idOf(n int) string { return strings.Repeat(fmt.Sprint(n), 32) }

func newWalk(t *testing.T) *walk {
	w := &walk{none: map[string]marks.Found{}, marks: []look{{name: "no mark"}, {name: "a mark that nobody can decode", found: later},
		{name: "another one", found: marks.Found{Data: later.Data, Revision: later.Revision + 1}}}, answers: []look{{name: "no answer"}}}
	put := func(name string, mark native.Mark, isWritten bool) {
		data, err := native.EncodeMark(mark)
		require.NoError(t, err)
		w.marks = append(w.marks, look{name, marks.Found{Data: data, Revision: 7, Expires: isWritten}, mark})
	}
	for n := range names {
		id := idOf(n + 1)
		put(id[:1]+" stands", native.Mark{State: native.MarkStateStands, ID: id, At: noon, Host: "h", Title: "t"}, false)
		for _, reason := range []string{native.MarkEndSession, native.MarkEndResumed} {
			put(id[:1]+" ended: "+reason, native.Mark{State: native.MarkStateEnded, ID: id, At: noon, Reason: reason}, reason == native.MarkEndResumed)
		}
		put(id[:1]+" ended by somebody else, and written again", native.Mark{State: native.MarkStateEnded, ID: id, At: noon, Reason: native.MarkEndSession}, true)
		w.none[id] = answerOf(t, native.AnswerStateNone, id, 7)
		w.answers = append(w.answers, look{name: "nothing waits for " + id[:1], found: answerOf(t, native.AnswerStateNone, id, 7)},
			look{name: "mail waits for " + id[:1], found: answerOf(t, native.AnswerStateWaits, id, 7)})
	}
	for hours := range 2 {
		put(fmt.Sprintf("an operator's end %d", hours+1),
			native.Mark{State: native.MarkStateEnded, ID: native.UndecodableMarkID, At: noon.Add(time.Duration(hours) * time.Hour), Reason: native.MarkEndOperator}, false)
	}
	return w
}

// named gives the names of a state anew.
func (w *walk) named(is marks.Agent) place {
	by := map[string]string{"": "", native.UndecodableMarkID: native.UndecodableMarkID}
	name := func(id string) string {
		if _, isNamed := by[id]; !isNamed {
			by[id] = idOf(len(by) - 1)
		}
		return by[id]
	}
	is.MarkID, is.OpenID, is.FoundID = name(is.MarkID), name(is.OpenID), name(is.FoundID)
	is.OwedEnds = slices.Clone(is.OwedEnds)
	for i := range is.OwedEnds {
		is.OwedEnds[i].ID = name(is.OwedEnds[i].ID)
	}
	if is.RestID != "" {
		is.RestID = "a question for rest"
	}
	if is.FoundNumber != 0 {
		is.FoundNumber = later.Revision
	}
	if is.ReportID != "" {
		is.ReportID = "a question"
	}
	if !is.OperatorEndedAt.IsZero() {
		is.OperatorEndedAt = noon
	}
	sleptOn := name(cmp.Or(idIn(is.Mail), idIn(is.Roles)))
	if sleptOn != "" && is.State != marks.AgentSuspending {
		is.Mail, is.Roles = w.none[sleptOn], w.none[sleptOn]
	} else if sleptOn != "" {
		for _, kept := range []*marks.Found{&is.Mail, &is.Roles} {
			if kept.Data != nil {
				*kept = w.none[sleptOn]
			}
		}
	}
	return place{record: is, sleptOn: sleptOn}
}

// answered holds the id of each answer that a search has made, by its first byte. A search asks for it millions of times.
var answered sync.Map

func idIn(answer marks.Found) string {
	if len(answer.Data) == 0 {
		return ""
	}
	id, isKnown := answered.Load(&answer.Data[0])
	if !isKnown {
		id, _ = answered.LoadOrStore(&answer.Data[0], marks.AnswerID(answer.Data))
	}
	return id.(string)
}

// knows reports whether the record names the mark with id, or has frozen the agent on answers to it.
func knows(is marks.Agent, id string) bool {
	return is.HasMark(id) || is.FoundID == id || idIn(is.Mail) == id || idIn(is.Roles) == id || slices.ContainsFunc(is.OwedEnds, func(owed marks.OwedEnd) bool { return owed.ID == id })
}

// drops says whether a change that proves nothing about the answers to the record's mark leaves it out, or an end by somebody else
// that the owner has not written again.
func drops(is, next marks.Agent) string {
	for _, owed := range is.OwedEnds {
		if !slices.Contains(next.OwedEnds, owed) {
			return "the record has lost an end by somebody else that its owner has not written again"
		}
	}
	if id := cmp.Or(is.MarkID, is.OpenID); id != "" && !knows(next, id) && !is.IsMarkOver {
		return "the record has lost the mark whose end an answer can wait for"
	}
	return ""
}

// another is a mark that the record does not name.
func another(is marks.Agent) string {
	for n := range names {
		if id := idOf(n + 1); !knows(is, id) {
			return id
		}
	}
	return ""
}

// owing are the states like p in which the owner also owes an end by somebody else: of the record's own mark, of another one, or of
// one that nobody can name. The end of its own mark gives a suspend up, and each other one does where the suspend has no mark yet. It
// has none where the record of p was tried before.
func (w *walk) owing(p place, isChecked bool) (all []place) {
	if _, isTried := w.tried.LoadOrStore(place{record: p.record, sleptOn: p.sleptOn}.key(), true); isTried || !isChecked {
		return nil
	}
	its, isSuspending := cmp.Or(p.record.MarkID, p.record.OpenID), p.record.State == marks.AgentSuspending
	if isSuspending && its == "" {
		return nil
	}
	for _, id := range []string{its, another(p.record), native.UndecodableMarkID} {
		if owes := p; id != "" && !(isSuspending && id == its) {
			owes.record.OwedEnds = []marks.OwedEnd{{ID: id, As: native.MarkEndSession}}
			all = append(all, owes)
		}
	}
	return all
}

func (w *walk) steps(p place) (steps []step) {
	record := place{record: p.record, sleptOn: p.sleptOn}.key()
	moves, isKnown := w.known.Load(record)
	if !isKnown {
		moves, _ = w.known.LoadOrStore(record, w.moves(p.record))
	}
	return p.steps(moves.([]move))
}

func (p place) steps(moves []move) (steps []step) {
	for _, m := range moves {
		if m.needs != nil && !m.needs(p.truth) {
			continue
		}
		next := m.named
		next.truth = p.truth
		next.truth.isMarkSeen = next.truth.isMarkSeen && m.to.MarkID == p.record.MarkID
		if m.does != nil {
			m.does(&next.truth)
		}
		wrong := ""
		if m.wrong != nil {
			wrong = m.wrong(p.truth)
		}
		if !m.to.OperatorEndedAt.Equal(next.truth.answered) {
			wrong = cmp.Or(wrong, "the record has lost the time of the operator's end")
		}
		if !next.truth.answered.IsZero() {
			next.truth.answered = noon
		}
		steps = append(steps, step{m.name, next, cmp.Or(wrong, next.breaks())})
	}
	return steps
}

// isFit reports whether the program lets anybody act by the record: it compares one that says that the agent runs with the
// runtime first.
func isFit(is marks.Agent) func(truth) bool {
	return func(t truth) bool {
		return !t.isAsleep || is.IsDeleted || is.State != marks.AgentRunning && is.State != marks.AgentSuspending
	}
}

func always(wrong string) func(truth) string { return func(truth) string { return wrong } }

func (w *walk) moves(is marks.Agent) (moves []move) {
	defer func() {
		seen := map[string]bool{}
		all := moves
		moves = nil
		for _, m := range all {
			m.named = w.named(m.to)
			if effect := m.effect + m.named.key(); m.effect == "" || !seen[effect] {
				seen[effect] = true
				moves = append(moves, m)
			}
		}
		moves = slices.Clip(moves)
	}()
	add := func(name string, record marks.Agent, does func(*truth)) *move {
		moves = append(moves, move{name: name, to: record, does: does, wrong: always(drops(is, record))})
		return &moves[len(moves)-1]
	}
	asks := func(name string, record marks.Agent, does func(*truth)) *move {
		m := add(name, record, does)
		if record.State == marks.AgentStarting && record.ReportID == is.ReportID {
			m.wrong = always("a report from before that start counts")
		}
		return m
	}
	isAsleep, isAwake := func(t truth) bool { return t.isAsleep }, func(t truth) bool { return !t.isAsleep }
	{
		add("the program suspends", is.Suspend(), func(t *truth) {
			if is.IsAtRest() && !is.IsDeleted {
				t.isEnded = false
			}
		}).needs = isFit(is)
	}
	if is.State != marks.AgentStarting {
		asks("the program starts", is.Start(), nil)
	}
	add("the program deletes", is.Delete(), nil)
	if !is.IsDeleted && is.State != marks.AgentSuspended {
		asks("the runtime shows it suspended", is.FoundSuspended(), func(t *truth) { t.canBeAnswered = true }).needs = isAsleep
	}
	if is.State == marks.AgentStarting {
		add("the agent starts", is, func(t *truth) { t.isAsleep = false }).needs = isAsleep
	}
	add("a report comes", is.ReportBack(is.ReportID), func(t *truth) { t.isUnheard = false }).needs = isAwake
	add("a report to an earlier question comes", is.ReportBack("an earlier question"), nil)
	lost := is
	for _, store := range []*string{&lost.MarkStore, &lost.OpenStore, &lost.UnmarkedIn} {
		if *store != "" {
			*store = gone
		}
	}
	add("the store is lost", lost, func(t *truth) { t.canStand, t.isMarkSeen, t.isRefused = false, false, false })
	for _, isAsleep := range []bool{false, true} {
		add(fmt.Sprintf("the record comes back as it was once, asleep %t", isAsleep), is, func(t *truth) {
			*t = truth{isAsleep: isAsleep, canStand: is.FoundID != "" || cmp.Or(is.MarkID, is.OpenID) != "" && !is.IsMarkOver, canBeAnswered: is.MayHaveAnswers, isMarkSeen: is.MarkStore == here,
				isOpenFirst: is.State == marks.AgentSuspending && is.OpenID != "", isUnheard: is.State == marks.AgentRunning && is.ReportID != "",
				isEndTaken: is.IsMarkOver, isRefused: is.UnmarkedIn == here, isEnded: is.MarkEndedAs != "",
				isOperatorOwed: is.MarkEndedAs == native.MarkEndOperator && !is.IsMarkOver, answered: is.OperatorEndedAt}
		})
	}
	lefts := sync.OnceValue(func() []marks.Left { return w.lefts(is) })
	for _, at := range w.marks {
		if isAlike(is, at.mark.ID) {
			continue
		}
		first, second := is.JudgeMark(here, at.found, nil), is.JudgeMark(here, at.found, &at.found)
		if moves = append(moves, w.after(is, at, first, lefts)...); second != first {
			moves = append(moves, w.after(is, at, second, lefts)...)
		}
	}
	for _, at := range w.answers {
		if isAlike(is, idIn(at.found)) {
			continue
		}
		for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
			act := is.JudgeAnswer(kind, at.found, nil)
			if act == marks.ActLookAgain {
				act = is.JudgeAnswer(kind, at.found, &at.found)
			}
			switch act {
			case marks.ActKeep:
				keeps := is.Keep(kind, at.found)
				add(at.name, keeps, func(t *truth) { t.isAsleep = keeps.State == marks.AgentSuspended }).needs = isFit(is)
			case marks.ActStart:
				asks(at.name, is.Start(), nil).needs = isFit(is)
			case marks.ActMarked:
				moves = append(moves, w.marked(is, at.name))
			case marks.ActHear:
				add(at.name+" (hear)", is.Hears(), func(t *truth) { t.canBeAnswered = true }).needs = isFit(is)
			case marks.ActNone:
				if at.found.Data != nil && is.RestID != "" {
					add(at.name, is, nil).wrong = always("an answer is there, and a process that has looked before it came can save that none is")
				}
			}
		}
	}
	return moves
}

func (w *walk) marked(is marks.Agent, name string) move {
	to := is.Marked()
	if is.State != marks.AgentSuspending {
		to = to.Start()
	}
	return move{name: name, to: to, needs: isFit(is), does: func(t *truth) { t.isMarkSeen, t.isOpenFirst = is.OpenStore == here, false }}
}

func (w *walk) after(is marks.Agent, at look, act marks.Act, lefts func() []marks.Left) (moves []move) {
	name := at.name + " (" + act.String() + ")"
	add := func(how string, record marks.Agent, wrong func(truth) string, does func(*truth)) {
		moves = append(moves, move{name: name + how, to: record, needs: isFit(is), does: does, wrong: wrong})
	}
	switch act {
	case marks.ActMark:
		goesUp := func(t truth) string {
			if isLost := isByAnother(at) && !slices.Contains(is.OwedEnds, marks.OwedEnd{ID: at.mark.ID, As: at.mark.Reason}); isLost {
				return "a mark takes the place of an end by somebody else that the record does not owe"
			}
			if t.isEnded {
				return "a mark goes up although somebody has ended this suspend"
			}
			return ""
		}
		isFirst := is.State == marks.AgentSuspending
		if isFirst && !is.HasOpenMark(here) {
			moves = append(moves, w.clears(is.Start().Hears(), at)...)
			if is.MayHaveAnswers && is.RestID == "" {
				add(": no answer, so it asks for two looks", is.AsksRest(), nil, func(*truth) {})
				return moves
			}
		}
		if is.HasOpenMark(here) {
			add(": sent again", is, func(t truth) string {
				if t.isOpenFirst {
					return "the only mark of a suspend is sent again"
				}
				return goesUp(t)
			}, func(t *truth) { t.canStand = true })
		} else {
			add(": sent", is.Opens(another(is), here, noon), goesUp, func(t *truth) {
				t.canStand, t.canBeAnswered, t.isOpenFirst = true, true, isFirst
			})
		}
	case marks.ActMarked:
		moves = append(moves, w.marked(is, name))
	case marks.ActEnd:
		for _, ending := range endings(is, at, lefts) {
			if ending.Step == marks.EndOwes {
				owes := is.Owes(ending.ID, true)
				add(": an answer waits for the end that is there", owes, always(drops(is, owes)), func(t *truth) { t.canBeAnswered, t.isEndTaken, t.isEnded = true, false, t.isOperatorOwed })
			}
			if ending.Step != marks.EndGoes {
				continue
			}
			id := cmp.Or(ending.ID, another(is))
			over := is.Over(id, ending.Reason)
			lost := marks.Agent{OwedEnds: slices.DeleteFunc(slices.Clone(is.OwedEnds), func(owed marks.OwedEnd) bool { return owed == marks.OwedEnd{ID: id, As: ending.Reason} })}
			wrong := func(t truth) string {
				return cmp.Or(endsTooSoon(is)(t), drops(lost, over), spoils(at, ending))
			}
			takes := func(isMarkOver bool) func(*truth) {
				return func(t *truth) {
					t.canStand, t.isEndTaken = false, t.isEndTaken || isMarkOver
					t.isOperatorOwed = t.isOperatorOwed && ending.Reason == native.MarkEndSession
				}
			}
			add(": taken", over, wrong, takes(over.IsMarkOver))
			add(": taken, and not noted", is, wrong, takes(id == is.MarkID))
		}
	case marks.ActAdopt:
		adopts, wrong := is.Adopts(at.found), ""
		if adopts.ReportID == is.ReportID && !is.IsDeleted {
			wrong = "a report from before that mark was found counts"
		}
		add("", adopts, always(cmp.Or(wrong, drops(is, adopts))), func(t *truth) { t.canStand, t.canBeAnswered, t.isUnheard = true, true, true })
	case marks.ActStart:
		if is.State == marks.AgentSuspending {
			add("", is.Start(), nil, func(*truth) {})
		} else {
			add(": refused two times", is.Unmarked(here).Start(), nil, func(t *truth) { t.isRefused = true })
		}
	case marks.ActClear:
		if at.mark.Reason == "" || at.mark.Reason == native.MarkEndResumed {
			moves = append(moves, w.clears(is, at)...)
		}
	}
	if noted, isNew := is.Notes(at.found, another(is)); isNew {
		moves = append(moves, notes(is, at, noted))
	} else if act == marks.ActEnded || act == marks.ActAnswer {
		add("", is, always("an end by somebody else is judged as new, and the record has it"), func(*truth) {})
	}
	return moves
}

// notes is the record that takes an end by somebody else. The loop takes each one that it has read, whatever its key holds by then. The
// record of an agent that is away goes on without the mark before the one that has ended, as it does once that one stands: the agent
// reports back before the owner ends any mark that the record does not name.
func notes(is marks.Agent, at look, noted marks.Agent) move {
	wrong := drops(is, noted)
	if is.State != marks.AgentRunning {
		wrong = drops(marks.Agent{OwedEnds: is.OwedEnds}, noted)
	}
	return move{name: at.name + ": noted", to: noted, needs: isFit(is), wrong: always(wrong), does: func(t *truth) {
		t.canBeAnswered, t.isEndTaken = true, t.isEndTaken && noted.IsMarkOver
		isOfSuspend := is.HasMark(at.mark.ID) || is.State == marks.AgentRunning && cmp.Or(is.MarkID, is.OpenID) == ""
		if at.mark.Reason == native.MarkEndResumed || at.mark.Reason != native.MarkEndOperator && !isOfSuspend {
			return
		}
		if t.isEnded = true; at.mark.Reason == native.MarkEndOperator {
			t.isOperatorOwed, t.answered = true, at.mark.At
		}
	}}
}

func isByAnother(at look) bool {
	return at.mark.State == native.MarkStateEnded && at.mark.Reason == native.MarkEndSession && !at.found.Expires
}

// spoils says whether an end takes the place of one by somebody else that the owner has not written again, or gives it another reason.
func spoils(at look, ending marks.Ending) string {
	if isByAnother(at) && (ending.ID != at.mark.ID || ending.Reason != at.mark.Reason) {
		return "an end takes the place of one by somebody else that its owner has not written again"
	}
	return ""
}

// isAlike reports whether the mark with id is one of those that the record does not know, but for the first of them. They are
// all alike to it.
func isAlike(is marks.Agent, id string) bool {
	return id != "" && id != native.UndecodableMarkID && !knows(is, id) && id != another(is)
}

// lefts are looks at both answers: one that finds none, and one for each mark that an answer can be about.
func (w *walk) lefts(is marks.Agent) []marks.Left {
	lefts := []marks.Left{{}}
	for id, none := range w.none {
		if isAlike(is, id) {
			continue
		}
		lefts = append(lefts, marks.Left{Mail: none}, marks.Left{Roles: none})
	}
	return lefts
}

// pairs are looks at both answers that can find one, or one each: to one mark or to two, of which the record can know none.
func (w *walk) pairs(is marks.Agent) []marks.Left {
	pairs, first, second := w.lefts(is), another(is), ""
	for n := range names {
		if id := idOf(n + 1); id != first && !knows(is, id) {
			second = id
			break
		}
	}
	for mail, none := range w.none {
		for roles, other := range w.none {
			if isTwoUnknown := mail == second && roles == first; isTwoUnknown || !isAlike(is, mail) && !isAlike(is, roles) {
				pairs = append(pairs, marks.Left{Mail: none, Roles: other})
			}
		}
	}
	return pairs
}

// endings are the steps that the owner can take for an end over at, by one look at both answers and by two. Those find none, one to the
// mark at hand, or one to another.
func endings(is marks.Agent, at look, lefts func() []marks.Left) []marks.Ending {
	first := is.OwnEnd(at.found, nil, nil)
	if first.Step != marks.EndNeedsAnswers {
		return []marks.Ending{first}
	}
	var all []marks.Ending
	other := ""
	for _, left := range lefts() {
		if id := cmp.Or(idIn(left.Mail), idIn(left.Roles)); id != "" && id != at.mark.ID {
			if other = cmp.Or(other, id); id != other {
				continue
			}
		}
		for _, before := range []*marks.Left{nil, &left} {
			if ending := is.OwnEnd(at.found, &left, before); !slices.Contains(all, ending) {
				all = append(all, ending)
			}
		}
	}
	return all
}

func isNamedBy(is marks.Agent, id string) bool { return is.HasMark(id) || id != "" && is.FoundID == id }

// isNew reports whether the owner knows nothing of the mark with id, neither from its record nor by an end of it at hand. Its agent
// can sleep under that mark, unless the owner deletes it.
func isNew(is marks.Agent, at look, id string) bool {
	return !is.IsDeleted && !knows(is, id) && (at.mark.State != native.MarkStateEnded || at.mark.ID != id)
}

func (w *walk) clears(is marks.Agent, at look) (moves []move) {
	try := func(left marks.Left, before *marks.Left, isWhole, goesSoon bool) {
		next, isChanged := is.Clears(at.found, left, before, isWhole, goesSoon)
		if !isChanged {
			return
		}
		hasFound, isStranger := false, false
		for _, found := range []marks.Found{left.Mail, left.Roles} {
			hasFound = hasFound || found.Data != nil
			isStranger = isStranger || isNamedBy(next, idIn(found)) && isNew(is, at, idIn(found))
		}
		wrong := drops(is, next)
		switch isPair := isWhole && before != nil; {
		case hasFound && (next.IsAtRest() || next.RestID != ""):
			wrong = cmp.Or(wrong, "an answer is there, and the record says that none is, or is about to")
		case next.IsAtRest() && !(isPair && is.RestID != ""):
			wrong = cmp.Or(wrong, "the record is at rest without two looks that it has asked for")
		}
		effect := fmt.Sprint(wrong, hasFound, isWhole && before != nil, next.MarkID != is.MarkID, isStranger)
		moves = append(moves, move{name: at.name + " (clear)", to: next, effect: effect, needs: isFit(is), wrong: always(wrong), does: func(t *truth) {
			t.isEndTaken = t.isEndTaken && next.IsMarkOver
			if hasFound {
				t.canBeAnswered = true
			} else if isWhole && before != nil {
				t.canBeAnswered = false
			}
			if next.MarkID != is.MarkID || next.IsAtRest() {
				t.isEnded = false
			}
			if isStranger {
				t.canStand, t.isUnheard = true, true
			}
		}})
	}
	for _, left := range w.pairs(is) {
		try(left, nil, false, false)
		try(left, nil, true, false)
		try(left, &left, true, false)
		if id := cmp.Or(idIn(left.Mail), idIn(left.Roles)); id != "" && id == at.mark.ID {
			try(left, &left, true, true)
		}
	}
	return moves
}

// endsTooSoon says whether an end goes out for an agent that sleeps, or over a mark that was found beside the record and for
// whose agent there is no report yet. Such a mark stays one of those until the report, whatever answer has named it since.
func endsTooSoon(is marks.Agent) func(truth) string {
	return func(t truth) string {
		switch {
		case is.IsDeleted:
			return ""
		case t.isAsleep:
			return "an end goes out while its agent sleeps"
		case t.isUnheard:
			return "a mark can end that the record did not name, before its agent has reported back"
		default:
			return ""
		}
	}
}

// breaks says what the record has lost of the truth, or allows without evidence.
func (p place) breaks() string {
	is, now := p.record, p.truth
	isAsleep := is.State == marks.AgentSuspended || is.State == marks.AgentStarting
	switch {
	case now.canBeAnswered && !is.MayHaveAnswers:
		return "an answer can be left, and the record does not say so"
	case now.canStand && is.IsAtRest():
		return "a mark can stand, and the record is at rest"
	case now.canStand && is.IsOver() && is.ReportID == "":
		return "a mark can stand, and the owner owes no end"
	case is.OpenStore != "" && is.State != marks.AgentSuspending && now.isOpenFirst:
		return "the only mark of a suspend is left to be sent again"
	case is.IsMarkOver && !now.isEndTaken:
		return "the end of the record's mark counts as taken, and the store has taken none"
	case now.isOperatorOwed && (is.IsOver() || is.IsAtRest()):
		return "an operator has ended a mark, and the owner owes no end of its own for that"
	case isAsleep && now.isEnded && is.MarkEndedAs == "":
		return "the record has lost that somebody has ended this suspend"
	case isAsleep && is.AllowsComplete(here) && !now.isEnded && !now.isRefused && !now.isMarkSeen:
		return "complete may name a store in which nobody has seen the mark of an agent that sleeps"
	default:
		return ""
	}
}

func TestNoChangeOfTheRecordDropsWhatIsOwedOrGivesBackWhatIsSpent(t *testing.T) {
	t.Parallel()
	_, summary, wrong := search(t, true)
	if wrong != "" {
		t.Fatal(wrong)
	}
	t.Log(summary)
}

// recordsOf returns every record that the walk comes to. What a change does wrong is the walk's own test's to say.
func recordsOf(t *testing.T) []marks.Agent {
	searched.once.Do(func() { searched.records, _, _ = search(t, false) })
	require.NotEmpty(t, searched.records, "the search has not ended")
	return searched.records
}

// searched is the one search of this process for records, which more than one test uses.
var searched struct {
	once    sync.Once
	records []marks.Agent
}

// search goes through the whole walk. isChecked says that it ends with the first change that is wrong, and tries each change with one
// more end that is owed.
func search(t *testing.T, isChecked bool) (reached []marks.Agent, summary, wrong string) {
	w := newWalk(t)
	type came struct{ from, by string }
	start := place{}
	from, records := map[string]came{start.key(): {}}, map[string]bool{}
	type found struct {
		to        place
		by, wrong string
	}
	for next := []place{start}; len(next) > 0; {
		all := make([][]found, len(next))
		sideBySide(len(next), func(i int) {
			seen := map[string]bool{}
			for _, owing := range w.owing(next[i], isChecked) {
				moves := w.moves(owing.record)
				for _, owing.truth.isAsleep = range []bool{false, true} {
					for _, s := range owing.steps(moves) {
						if s.wrong != "" {
							all[i] = append(all[i], found{to: s.to, by: fmt.Sprintf("%s, while it owes %+v", s.name, owing.record.OwedEnds), wrong: s.wrong})
						}
					}
				}
			}
			for _, s := range w.steps(next[i]) {
				s.to.record.OwedEnds = nil
				if key := s.to.key(); s.wrong != "" || !seen[key] {
					seen[key] = true
					all[i] = append(all[i], found{to: s.to, by: s.name, wrong: s.wrong})
				}
			}
		})
		var after []place
		for i, p := range next {
			for _, s := range all[i] {
				key := s.to.key()
				_, isKnown := from[key]
				if !isKnown {
					from[key] = came{p.key(), s.by}
				}
				if s.wrong != "" && isChecked {
					trace := []string{s.by}
					for at := p.key(); from[at].by != ""; at = from[at].from {
						trace = append(trace, from[at].by)
					}
					slices.Reverse(trace)
					return nil, "", fmt.Sprintf("%s:\n  %s\n%+v\n%+v", s.wrong, strings.Join(trace, "\n  "), p, s.to)
				}
				if isKnown {
					continue
				}
				after = append(after, s.to)
				text, err := json.Marshal(s.to.record)
				require.NoError(t, err)
				if records[string(text)] {
					continue
				}
				records[string(text)] = true
				reached = append(reached, s.to.record)
				var read marks.Agent
				require.NoError(t, json.Unmarshal(text, &read))
				require.Equal(t, s.to.record, read)
			}
		}
		next = after
	}
	return reached, fmt.Sprintf("%d states with %d records", len(from), len(records)), ""
}

// sideBySide calls do for each number below n, on every processor.
func sideBySide(n int, do func(i int)) {
	var group sync.WaitGroup
	workers := runtime.GOMAXPROCS(0)
	for worker := range workers {
		group.Go(func() {
			for i := worker; i < n; i += workers {
				do(i)
			}
		})
	}
	group.Wait()
}
