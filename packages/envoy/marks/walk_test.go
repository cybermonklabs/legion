package marks_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

const (
	names = 4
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
	// the only one of a suspend, and isReported that the agent has reported back since the mark was found that the record
	// did not name.
	isMarkSeen, isOpenFirst, isReported bool
	// isEndTaken says that the store has taken the owner's own end of the record's mark since it was owed last.
	isEndTaken bool
	// isRefused says that the store has refused a mark for good, and endedAs what an end by somebody else said of this suspend.
	isRefused bool
	endedAs   string
	// answered is the time of the last end by an operator that the owner has answered.
	answered time.Time
}

type place struct {
	record marks.Agent
	truth  truth
}

// key tells two states apart. TestTheWalkTellsEveryFieldApart holds it to the fields of the record.
func (p place) key() string {
	is, now := p.record, p.truth
	key := make([]byte, 0, 64)
	for _, word := range []string{is.MarkID, is.MarkStore, is.OpenID, is.OpenStore, is.UnmarkedIn, is.MarkEndedAs, is.FoundID, is.ReportID, now.endedAs} {
		key = append(key, word[:min(len(word), 2)]...)
		key = append(key, '/')
	}
	for _, at := range []time.Time{is.SuspendedAt, is.OperatorEndedAt, now.answered} {
		key = append(key, byte('0'+at.Hour()))
	}
	key = append(key, byte('0'+int(is.State)))
	for _, is := range []bool{is.Mail.Data != nil, is.Roles.Data != nil, is.IsMarkOver, is.MayHaveAnswers, is.IsDeleted, now.isAsleep, now.canStand,
		now.canBeAnswered, now.isMarkSeen, now.isOpenFirst, now.isReported, now.isEndTaken, now.isRefused} {
		if is {
			key = append(key, '1')
		} else {
			key = append(key, '0')
		}
	}
	return string(key)
}

type step struct {
	name string
	to   place
	// wrong says what this step does that no step may do.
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
// The search ends since the names are given anew after each step: a record names three marks at most and one question, and
// each store but the present one is one that was lost. That holds as long as marks.Agent compares ids and stores for being
// the same alone. A look can find any mark, so it also finds each one that was forgotten.
//
// A record can come back from a backup at any step, beside an agent that sleeps or works by now and whatever a look finds.
// Then it owes nothing for what it has never known. The program compares it with the runtime before it hands it out, as
// markowner.Records asks: no act follows from a record that says that the agent runs while that agent sleeps.
type walk struct {
	marks, answers []look
	// none is the answer "nothing waits" to the record's mark.
	none marks.Found
}

func idOf(n int) string { return strings.Repeat(fmt.Sprint(n), 32) }

func newWalk(t *testing.T) *walk {
	w := &walk{marks: []look{{name: "no mark"}, {name: "a mark that nobody can decode", found: later}}, answers: []look{{name: "no answer"}}}
	put := func(name string, mark native.Mark) {
		data, err := native.EncodeMark(mark)
		require.NoError(t, err)
		w.marks = append(w.marks, look{name, marks.Found{Data: data, Revision: 7}, mark})
	}
	for n := range names {
		id := idOf(n + 1)
		put(id[:1]+" stands", native.Mark{State: native.MarkStateStands, ID: id, At: noon, Host: "h", Title: "t"})
		for _, reason := range []string{native.MarkEndSession, native.MarkEndResumed} {
			put(id[:1]+" ended: "+reason, native.Mark{State: native.MarkStateEnded, ID: id, At: noon, Reason: reason})
		}
		w.answers = append(w.answers, look{name: "nothing waits for " + id[:1], found: answerOf(t, native.AnswerStateNone, id, 7)},
			look{name: "mail waits for " + id[:1], found: answerOf(t, native.AnswerStateWaits, id, 7)})
	}
	for hours := range 2 {
		put(fmt.Sprintf("an operator's end %d", hours+1),
			native.Mark{State: native.MarkStateEnded, ID: native.UndecodableMarkID, At: noon.Add(time.Duration(hours) * time.Hour), Reason: native.MarkEndOperator})
	}
	w.none = answerOf(t, native.AnswerStateNone, idOf(1), 7)
	return w
}

// named gives the names of a state anew.
func (w *walk) named(p place) place {
	is, by := &p.record, map[string]string{"": "", native.UndecodableMarkID: native.UndecodableMarkID}
	for _, id := range []*string{&is.MarkID, &is.OpenID, &is.FoundID} {
		if _, isNamed := by[*id]; !isNamed {
			by[*id] = idOf(len(by) - 1)
		}
		*id = by[*id]
	}
	if is.ReportID != "" {
		is.ReportID = "a question"
	}
	isAsked := is.State == marks.AgentSuspending || is.State == marks.AgentSuspended
	for _, kept := range []*marks.Found{&is.Mail, &is.Roles} {
		if kept.Data != nil && isAsked {
			*kept = w.none
		} else {
			*kept = marks.Found{}
		}
	}
	return p
}

// drops says whether a change that proves nothing about the answers to the record's mark has another mark take its place.
func drops(is, next marks.Agent) string {
	if id := cmp.Or(is.MarkID, is.OpenID); id != "" && cmp.Or(next.MarkID, next.OpenID) != id && !is.IsMarkOver {
		return "the record has lost the mark whose end an answer can wait for"
	}
	return ""
}

// another is a mark that the record does not name.
func another(is marks.Agent) string {
	for n := range names {
		if id := idOf(n + 1); !is.HasMark(id) && id != is.FoundID {
			return id
		}
	}
	return ""
}

func (w *walk) steps(p place) (steps []step) {
	is := p.record
	add := func(name string, record marks.Agent, change func(*truth)) {
		next := place{record, p.truth}
		if change != nil {
			change(&next.truth)
		}
		next.truth.isMarkSeen = next.truth.isMarkSeen && record.MarkID == is.MarkID
		steps = append(steps, step{name: name, to: next, wrong: drops(is, record)})
	}
	asks := func(name string, record marks.Agent) {
		add(name, record, nil)
		if record.State == marks.AgentStarting && record.ReportID == is.ReportID {
			steps[len(steps)-1].wrong = "a report from before that start counts"
		}
	}
	isUnfit := p.truth.isAsleep && !is.IsDeleted && (is.State == marks.AgentRunning || is.State == marks.AgentSuspending)
	if !isUnfit {
		add("the program suspends", is.Suspend(), func(t *truth) {
			if is.IsAtRest() && !is.IsDeleted {
				t.endedAs = ""
			}
		})
	}
	if is.State != marks.AgentStarting {
		asks("the program starts", is.Start())
	}
	add("the program deletes", is.Delete(), nil)
	if p.truth.isAsleep && !is.IsDeleted && is.State != marks.AgentSuspended {
		asks("the runtime shows it suspended", is.FoundSuspended())
		steps[len(steps)-1].to.truth.canBeAnswered = true
	}
	if is.State == marks.AgentStarting && p.truth.isAsleep {
		add("the agent starts", is, func(t *truth) { t.isAsleep = false })
	}
	if !p.truth.isAsleep {
		add("a report comes", is.ReportBack(is.ReportID), func(t *truth) { t.isReported = true })
	}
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
			*t = truth{isAsleep: isAsleep, canBeAnswered: is.MayHaveAnswers, isMarkSeen: is.MarkStore == here,
				isOpenFirst: is.State == marks.AgentSuspending && is.OpenID != "", isReported: is.FoundID != "" && is.ReportID == "",
				isEndTaken: is.IsMarkOver, isRefused: is.UnmarkedIn == here, endedAs: is.MarkEndedAs, answered: is.OperatorEndedAt}
		})
	}
	if isUnfit {
		return steps
	}
	for _, at := range w.marks {
		first, second := is.JudgeMark(here, at.found, nil), is.JudgeMark(here, at.found, &at.found)
		if steps = append(steps, w.after(p, at, first)...); second != first {
			steps = append(steps, w.after(p, at, second)...)
		}
	}
	for _, at := range w.answers {
		for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
			act := is.JudgeAnswer(kind, at.found, nil)
			if act == marks.ActLookAgain {
				act = is.JudgeAnswer(kind, at.found, &at.found)
			}
			switch act {
			case marks.ActKeep:
				keeps := is.Keep(kind, at.found)
				add(at.name, keeps, func(t *truth) { t.isAsleep = keeps.State == marks.AgentSuspended })
			case marks.ActStart:
				asks(at.name, is.Start())
			case marks.ActMarked:
				steps = append(steps, w.marked(p, at.name))
			}
		}
	}
	return steps
}

func (w *walk) marked(p place, name string) step {
	next := place{p.record.Marked(), p.truth}
	next.truth.isMarkSeen, next.truth.isOpenFirst = p.record.OpenStore == here, false
	if p.record.State != marks.AgentSuspending {
		next.record = next.record.Start()
	}
	return step{name: name, to: next}
}

func (w *walk) after(p place, at look, act marks.Act) (steps []step) {
	is, name := p.record, at.name+" ("+act.String()+")"
	add := func(how string, record marks.Agent, wrong string, change func(*truth)) {
		next := place{record, p.truth}
		next.truth.isMarkSeen = next.truth.isMarkSeen && record.MarkID == is.MarkID
		change(&next.truth)
		steps = append(steps, step{name + how, next, wrong})
	}
	switch act {
	case marks.ActMark:
		wrong := ""
		if p.truth.endedAs != "" {
			wrong = "a mark goes up although somebody has ended this suspend"
		}
		isFirst := is.State == marks.AgentSuspending
		if isFirst {
			for _, id := range []string{another(is), ""} {
				add(": an answer is left", is.Start().Owes(id), "", func(t *truth) { t.canBeAnswered = true })
			}
		}
		if is.HasOpenMark(here) {
			if p.truth.isOpenFirst {
				wrong = "the only mark of a suspend is sent again"
			}
			add(": sent again", is, wrong, func(t *truth) { t.canStand = true })
		} else {
			add(": sent", is.Opens(another(is), here, noon), wrong, func(t *truth) {
				t.canStand, t.canBeAnswered, t.isOpenFirst = true, true, isFirst
			})
		}
	case marks.ActMarked:
		steps = append(steps, w.marked(p, name))
	case marks.ActEnd, marks.ActOver:
		id, wrong := at.mark.ID, p.endsTooSoon(at)
		if act == marks.ActOver {
			id = cmp.Or(is.EndID(), another(is))
		}
		ended := func(t *truth) {
			t.canStand, t.isEndTaken = false, t.isEndTaken || id != "" && id == cmp.Or(is.MarkID, is.OpenID, id)
		}
		if own := cmp.Or(is.MarkID, is.OpenID); act == marks.ActEnd && own != "" && own != at.mark.ID {
			wrong = "the end of another mark takes the place of the one that an answer can wait for"
		}
		add(": taken", is.Over(id), cmp.Or(wrong, drops(is, is.Over(id))), ended)
		add(": taken, and not noted", is, wrong, ended)
		if at.mark.State == native.MarkStateEnded && at.mark.ID == is.EndID() {
			add(": refused, and its reason noted", is.Ended(at.mark, ""), "", func(t *truth) {
				if t.isEndTaken = false; at.mark.Reason != native.MarkEndResumed {
					t.endedAs = at.mark.Reason
				}
			})
		}
	case marks.ActAdopt:
		adopts, wrong := is.Adopts(at.mark), ""
		if adopts.ReportID == is.ReportID {
			wrong = "a report from before that mark was found counts"
		}
		add("", adopts, cmp.Or(wrong, drops(is, adopts)), func(t *truth) { t.canStand, t.canBeAnswered, t.isReported = true, true, false })
	case marks.ActStart:
		if is.State == marks.AgentSuspending {
			add("", is.Start(), "", func(*truth) {})
		} else {
			add(": refused two times", is.Unmarked(here).Start(), "", func(t *truth) { t.isRefused = true })
		}
	case marks.ActEnded:
		add("", is.Ended(at.mark, another(is)).Start(), "", func(t *truth) {
			t.isEndTaken = false
			if t.canBeAnswered = true; at.mark.Reason != native.MarkEndResumed {
				t.endedAs = at.mark.Reason
			}
			if at.mark.Reason == native.MarkEndOperator {
				t.answered = at.mark.At
			}
		})
	case marks.ActClear:
		add(": two looks find none", is.Rest(), "", func(t *truth) { t.canBeAnswered, t.endedAs = false, "" })
		for _, id := range []string{is.EndID(), another(is), ""} {
			add(": an answer is left", is.Owes(id), "", func(t *truth) {
				t.canBeAnswered, t.isEndTaken = true, t.isEndTaken && id == ""
				if id != "" && id != is.MarkID {
					t.endedAs = ""
				}
			})
		}
	case marks.ActAnswer:
		add("", is.Answers(at.mark, another(is)), "", func(t *truth) {
			t.answered, t.endedAs, t.canBeAnswered, t.isEndTaken = at.mark.At, native.MarkEndOperator, true, false
		})
	}
	return steps
}

// endsTooSoon says whether an end goes out for an agent that sleeps, or over a mark that was found beside the record and for
// whose agent there is no report yet. Such a mark stays one of those until the report, whatever answer has named it since.
func (p place) endsTooSoon(at look) string {
	is, id := p.record, cmp.Or(at.mark.ID, native.UndecodableMarkID)
	isStanding, isFound := at.found.Data != nil && at.mark.State != native.MarkStateEnded, id == is.FoundID
	isNamed := is.HasMark(id) || at.mark.ID == "" && (is.MarkID != "" || is.OpenID != "")
	switch {
	case is.IsDeleted:
		return ""
	case p.truth.isAsleep:
		return "an end goes out while its agent sleeps"
	case isStanding && (isFound || !isNamed) && !(isFound && p.truth.isReported):
		return "a mark ends that the record did not name, before its agent has reported back"
	default:
		return ""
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
	case is.OpenID != "" && is.State != marks.AgentSuspending && now.isOpenFirst:
		return "the only mark of a suspend is left to be sent again"
	case is.IsMarkOver && !now.isEndTaken:
		return "the end of the record's mark counts as taken, and the store has taken none"
	case !is.OperatorEndedAt.Equal(now.answered):
		return "the record has lost the time of the operator's end"
	case isAsleep && now.endedAs != "" && is.MarkEndedAs != now.endedAs:
		return "the record has lost that somebody has ended this suspend"
	case isAsleep && is.AllowsComplete(here) && now.endedAs == "" && !now.isRefused && !now.isMarkSeen:
		return "complete may name a store in which nobody has seen the mark of an agent that sleeps"
	default:
		return ""
	}
}

func TestTheWalkTellsEveryFieldApart(t *testing.T) {
	t.Parallel()
	require.Equal(t, 16, reflect.TypeFor[marks.Agent]().NumField(), "a field of the record that place.key does not hold")
	require.Equal(t, 10, reflect.TypeFor[truth]().NumField())
}

func TestNoChangeOfTheRecordDropsWhatIsOwedOrGivesBackWhatIsSpent(t *testing.T) {
	t.Parallel()
	w := newWalk(t)
	type came struct{ from, by string }
	start := place{}
	from, records := map[string]came{start.key(): {}}, map[string]bool{}
	for next := []place{start}; len(next) > 0; {
		var after []place
		for _, p := range next {
			for _, s := range w.steps(p) {
				to := w.named(s.to)
				key := to.key()
				_, isKnown := from[key]
				if !isKnown {
					from[key] = came{p.key(), s.name}
				}
				if wrong := cmp.Or(s.wrong, to.breaks()); wrong != "" {
					trace := []string{s.name}
					for at := p.key(); from[at].by != ""; at = from[at].from {
						trace = append(trace, from[at].by)
					}
					slices.Reverse(trace)
					t.Fatalf("%s:\n  %s\n%+v\n%+v", wrong, strings.Join(trace, "\n  "), p, to)
				}
				if isKnown {
					continue
				}
				after = append(after, to)
				text, err := json.Marshal(to.record)
				require.NoError(t, err)
				var read marks.Agent
				require.NoError(t, json.Unmarshal(text, &read))
				require.Equal(t, to.record, read)
				records[string(text)] = true
			}
		}
		next = after
	}
	t.Logf("%d states with %d records", len(from), len(records))
}
