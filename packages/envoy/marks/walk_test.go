package marks_test

import (
	"cmp"
	"encoding/json"
	"fmt"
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
	// canStand says that a mark of the agent may stand in the store: one was sent, or found, and no end of the owner's own has
	// been taken since. canBeAnswered says that an answer may be left: no two looks have found none since.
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

func (p place) key() string { return fmt.Sprintf("%+v", p) }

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

// walk goes to each state that an owner's record can reach by the changes of marks.Agent, with every look, refusal, report
// and call of the program in any order. It applies an act as the loop of marks/markowner does, which has tests of its own.
//
// The state is finite although an agent can have any number of marks and reports, and a stack any number of stores. After
// each step the names are given anew: a record names three marks at most, only the last report counts, and each store but
// the present one is one that was lost. A look can find any mark, so it also finds each one that was forgotten.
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
	is.ReportsAsked = min(is.ReportsAsked, 1)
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
		if next.truth.isMarkSeen = next.truth.isMarkSeen && record.MarkID == is.MarkID; change != nil {
			change(&next.truth)
		}
		steps = append(steps, step{name: name, to: next, wrong: drops(is, record)})
	}
	asks := func(name string, record marks.Agent) {
		add(name, record, nil)
		if record.State == marks.AgentStarting && record.ReportsAsked == is.ReportsAsked {
			steps[len(steps)-1].wrong = "a report from before that start counts"
		}
	}
	add("the program suspends", is.Suspend(), func(t *truth) {
		if is.IsAtRest() && !is.IsDeleted {
			t.endedAs = ""
		}
	})
	if is.State != marks.AgentStarting {
		asks("the program starts", is.Start())
	}
	add("the program deletes", is.Delete(), nil)
	asks("the runtime shows it suspended", is.FoundSuspended())
	add("a report comes", is.ReportBack(is.ReportsAsked), func(t *truth) { t.isReported = true })
	if is.ReportsAsked > 0 {
		add("an earlier report comes", is.ReportBack(is.ReportsAsked-1), nil)
	}
	lost := is
	for _, store := range []*string{&lost.MarkStore, &lost.OpenStore, &lost.UnmarkedIn} {
		if *store != "" {
			*store = gone
		}
	}
	add("the store is lost", lost, func(t *truth) { t.canStand, t.isMarkSeen, t.isRefused = false, false, false })
	add("the record comes back as it was once", is, func(t *truth) {
		*t = truth{canBeAnswered: is.MayHaveAnswers, isMarkSeen: is.MarkStore == here, isOpenFirst: is.State == marks.AgentSuspending && is.OpenID != "",
			isReported: is.FoundID != "" && !is.MustReport, isEndTaken: is.IsMarkOver, isRefused: is.UnmarkedIn == here, endedAs: is.MarkEndedAs, answered: is.OperatorEndedAt}
	})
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
				add(at.name, is.Keep(kind, at.found), nil)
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
	case marks.ActEnd:
		wrong := ""
		isNamed := is.HasMark(at.mark.ID) || at.mark.ID == "" && (is.MarkID != "" || is.OpenID != "")
		if isFound := cmp.Or(at.mark.ID, native.UndecodableMarkID) == is.FoundID; !isNamed && !is.IsDeleted && !(isFound && p.truth.isReported) {
			wrong = "a mark ends that the record did not name, before its agent has reported back"
		}
		add(": taken", is.Over(at.mark.ID), cmp.Or(wrong, drops(is, is.Over(at.mark.ID))), func(t *truth) {
			t.canStand, t.isEndTaken = false, t.isEndTaken || is.MarkID == at.mark.ID || is.MarkID+is.OpenID == "" || is.MarkID == "" && is.OpenID == at.mark.ID
		})
	case marks.ActAdopt:
		adopts, wrong := is.Adopts(at.mark), ""
		if adopts.ReportsAsked == is.ReportsAsked {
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
	case marks.ActOver:
		add(": taken", is.Over(cmp.Or(is.EndID(), another(is))), "", func(t *truth) { t.canStand, t.isEndTaken = false, true })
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

// breaks says what the record has lost of the truth, or allows without evidence.
func (p place) breaks() string {
	is, now := p.record, p.truth
	isAsleep := is.State == marks.AgentSuspended || is.State == marks.AgentStarting
	switch {
	case now.canBeAnswered && !is.MayHaveAnswers:
		return "an answer can be left, and the record does not say so"
	case now.canStand && is.IsAtRest():
		return "a mark can stand, and the record is at rest"
	case now.canStand && is.IsOver() && !is.MustReport:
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
					t.Fatalf("%s:\n  %s\n%s\n%s", wrong, strings.Join(trace, "\n  "), p.key(), key)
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
