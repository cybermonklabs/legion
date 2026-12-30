package marks

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// SecondLookAfter is how long an owner waits at least before it looks again at a key for which it was
// told ActLookAgain: a server that was behind has caught up by then. A write that the store refused counts as
// a first look for as long.
const SecondLookAfter = 5 * time.Second

// Found is what an owner found under one of its keys, by a look or from its reader: the bytes, nil where
// it found nothing, and the number on which its next write of the key is conditional. Any server can answer
// a look, so an owner can find an older value, and nothing for a value that the server cannot read.
//
// Expires says that the value goes by itself after a time. The owner's own end does, and an end by somebody else stays until
// its owner has written that end again.
type Found struct {
	Data     []byte `json:"data,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
	Expires  bool   `json:"expires,omitempty"`
}

// Equal reports whether both are the same value under the same number.
func (f Found) Equal(other Found) bool {
	return f.Revision == other.Revision && (f.Data == nil) == (other.Data == nil) && bytes.Equal(f.Data, other.Data)
}

// AgentState is how far an owner's record has an agent.
type AgentState int

const (
	// AgentRunning is an agent that works, or that has none of its owner's marks to wait for.
	AgentRunning AgentState = iota
	// AgentSuspending is one that still works while the owner waits for both answers to its mark.
	AgentSuspending
	// AgentSuspended is one that the owner has frozen.
	AgentSuspended
	// AgentStarting is one that the owner starts again, until it has reported back after that start.
	AgentStarting
)

var agentStates = map[AgentState]string{
	AgentRunning:    "running",
	AgentSuspending: "suspending",
	AgentSuspended:  "suspended",
	AgentStarting:   "starting",
}

func (s AgentState) String() string {
	if name, ok := agentStates[s]; ok {
		return name
	}
	return fmt.Sprintf("AgentState(%d)", int(s))
}

// MarshalText returns the state's word, which is its form in an owner's record.
func (s AgentState) MarshalText() ([]byte, error) {
	name, ok := agentStates[s]
	if !ok {
		return nil, fmt.Errorf("marks: %s is no state of an agent", s)
	}
	return []byte(name), nil
}

// UnmarshalText reads the state's word, and refuses each other one.
func (s *AgentState) UnmarshalText(text []byte) error {
	for state, name := range agentStates {
		if name == string(text) {
			*s = state
			return nil
		}
	}
	return fmt.Errorf("marks: %q is no state of an agent", text)
}

// Agent is what an owner's record holds of one agent. Each of its methods is one change of the record, and leaves every
// field alone that it does not name.
//
// The mark: MarkID is the mark in force, and MarkStore the identity of the store in which it was found standing, empty
// where nobody has found it. OpenID is a mark that the owner is about to write in OpenStore, or has written without knowing
// yet that it stands. A process can write only a mark that its record names. While the agent is suspending, its open mark is
// written once, by the process that has named it: an answer to that mark freezes the agent. Each change out of that state
// makes it the MarkID. So the open mark of an agent in any other state is one that every process may write again. UnmarkedIn
// is the store that has refused a mark of the agent for good, since it holds a value there that nobody can read: the agent
// is started without one. SuspendedAt is the time of the first mark of this suspend, and goes with the report after its
// start: one that runs with it has never been frozen. Mail and Roles are the answers "nothing waits" that the owner has
// kept, and on which it froze the agent.
//
// Once the agent runs, MarkID is the mark whose end the owner owes or has written. OpenID without an OpenStore is then the
// other mark of the suspend, to which an answer can be left (Over, Owes): nobody writes that one again.
//
// What somebody else has ended: MarkEndedAs is the reason of that end, and the owner writes no mark again for this suspend. An
// operator's stays until the owner has answered it with an end of its own, whatever end is found after it.
// OperatorEndedAt is the time of the last end by an operator that the owner has answered. It stays over each later suspend.
//
// What the owner owes stays until its own proof is there, through every other change, a restart and a deletion among them:
//   - The end of its mark, until the store has taken the owner's own end of MarkID (IsMarkOver).
//   - The way to the last answer. MayHaveAnswers says that an answer to a mark of this agent can be left, whichever mark
//     that is. Only two looks that find none (Left.Judge) take that away (Rest), and they count from when the record asks for
//     them (AsksRest). RestID is that question. Each answer that anybody finds takes it away (Hears), so no process can save
//     what it has seen before that.
//   - Each end that somebody else has written, an operator apart, until the store has taken the owner's own write of it
//     (OwedEnds), whatever end goes before it.
//   - The end of a mark that stood although the record did not name it. FoundID is that mark, UndecodableMarkID for one
//     that nobody can decode or that has that very id. Such a mark is told from any other by its number in the store,
//     FoundNumber. That end waits for the agent's next report (Adopts), whatever else comes to name the mark. It is no
//     longer owed once the store has taken any own end after that: a key holds one value.
//
// ReportID is the question for which the record waits for a report of the agent, empty for none (ReportBack): each start
// asks one, and so does a mark that was found. IsDeleted says that the owner deletes the agent (Delete).
//
// The record can hold it as JSON: the zero Agent, of an agent that was never suspended, is {"state":"running"}.
type Agent struct {
	State           AgentState `json:"state"`
	MarkID          string     `json:"mark_id,omitempty"`
	MarkStore       string     `json:"mark_store,omitempty"`
	OpenID          string     `json:"open_id,omitempty"`
	OpenStore       string     `json:"open_store,omitempty"`
	UnmarkedIn      string     `json:"unmarked_in,omitempty"`
	SuspendedAt     time.Time  `json:"suspended_at,omitzero"`
	Mail            Found      `json:"mail,omitzero"`
	Roles           Found      `json:"roles,omitzero"`
	MarkEndedAs     string     `json:"mark_ended_as,omitempty"`
	OperatorEndedAt time.Time  `json:"operator_ended_at,omitzero"`
	IsMarkOver      bool       `json:"is_mark_over,omitempty"`
	MayHaveAnswers  bool       `json:"may_have_answers,omitempty"`
	FoundID         string     `json:"found_id,omitempty"`
	FoundNumber     uint64     `json:"found_number,omitempty"`
	OwedEnds        []OwedEnd  `json:"owed_ends,omitempty"`
	RestID          string     `json:"rest_id,omitempty"`
	ReportID        string     `json:"report_id,omitempty"`
	IsDeleted       bool       `json:"is_deleted,omitempty"`
}

// OwedEnd is the end of a mark by somebody else, with its reason, which the owner writes again.
type OwedEnd struct {
	ID string `json:"id"`
	As string `json:"as"`
}

// IsAtRest reports whether the owner has nothing to look at for the agent: it runs, and nothing is left of its last
// suspend, neither a mark that is owed its end nor an answer to one (Rest).
func (a Agent) IsAtRest() bool {
	return a.State == AgentRunning && a.EndID() == "" && !a.MayHaveAnswers
}

// IsOver reports whether the agent runs and is owed no end, and an answer can be left. One that is asked for a report is not:
// it can sleep under the mark that was found.
func (a Agent) IsOver() bool {
	return a.State == AgentRunning && a.ReportID == "" && (a.MayHaveAnswers || a.MarkID != "") && !a.isOwedEnd()
}

func (a Agent) isOwedEnd() bool { return a.isMarkOwed() || len(a.OwedEnds) > 0 || a.FoundID != "" }

func (a Agent) isMarkOwed() bool { return cmp.Or(a.MarkID, a.OpenID) != "" && !a.IsMarkOver }

func (a Agent) isOperatorOwed() bool { return a.MarkEndedAs == native.MarkEndOperator && !a.IsMarkOver }

func (a Agent) withoutMark() Agent {
	without := Agent{State: a.State, OperatorEndedAt: a.OperatorEndedAt, MayHaveAnswers: a.MayHaveAnswers, RestID: a.RestID,
		OwedEnds: a.OwedEnds, FoundID: a.FoundID, FoundNumber: a.FoundNumber, ReportID: a.ReportID, IsDeleted: a.IsDeleted}
	if a.isOperatorOwed() {
		without.MarkEndedAs = a.MarkEndedAs
	}
	return without
}

// Owes is the record of an agent that runs once an answer to the mark with id is left. The owner owes that end from then on.
// isEnded says that the end of that mark is what its key showed. The record also knows the mark on whose answers it froze the
// agent, which a repair can have replaced since. The agent can sleep under any other one, so the end of that waits for a
// report, as that of a mark that a look finds does (Adopts), unless its owner deletes the agent. The record can be older than
// the answer, as after a restore.
//
// An empty id is that of an answer that names no mark. No end takes it away, so the record waits until its service has.
func (a Agent) Owes(id string, isEnded bool) Agent {
	if a.State != AgentRunning || a.ReportID != "" {
		return a
	}
	switch frozenOn := (Left{a.Mail, a.Roles}); {
	case id == "" || id == a.MarkID:
	case a.HasMark(id) || isEnded || a.IsDeleted || frozenOn.MarkID(id) == id:
		other := cmp.Or(a.MarkID, a.OpenID)
		if id == a.OpenID {
			other = a.MarkID
		}
		a = a.withoutMark()
		a.MarkID, a.OpenID, a.Mail, a.Roles = id, other, frozenOn.Mail, frozenOn.Roles
	default:
		return a.withoutMark().finds(id, 0)
	}
	a.OpenStore, a.IsMarkOver = "", a.IsMarkOver && id == ""
	return a.Hears()
}

// Rest is the record of an agent that is owed no end once two looks since RestID was asked have found neither answer.
func (a Agent) Rest() Agent {
	if !a.IsOver() || a.RestID == "" {
		return a
	}
	a = a.withoutMark()
	a.MayHaveAnswers, a.RestID = false, ""
	return a
}

// Hears is the record once an answer was found that can be left (ActHear).
func (a Agent) Hears() Agent {
	a.MayHaveAnswers, a.RestID = true, ""
	return a
}

// AsksRest is the record once a look has found no answer, and two later ones may prove that none is left.
func (a Agent) AsksRest() Agent {
	if a.MayHaveAnswers && a.RestID == "" {
		a.RestID = NewID(rand.Reader)
	}
	return a
}

// EndID is the id under which the owner's own end goes next: that of the agent's mark, else that of a mark that somebody else
// has ended, else that of the mark that the record did not name. It is empty for an agent that has none, and where nobody could
// decode that one.
func (a Agent) EndID() string {
	id, _ := a.nextEnd()
	if id == native.UndecodableMarkID {
		return ""
	}
	return id
}

func (a Agent) nextEnd() (id, reason string) {
	if len(a.OwedEnds) > 0 && !a.isMarkOwed() {
		return a.OwedEnds[0].ID, a.OwedEnds[0].As
	}
	if id = cmp.Or(a.MarkID, a.OpenID, a.FoundID); id == native.UndecodableMarkID {
		id = ""
	}
	return id, a.reasonOf(id)
}

// HasMark reports whether id is that of the agent's mark or of the open one.
func (a Agent) HasMark(id string) bool { return id != "" && (id == a.MarkID || id == a.OpenID) }

func (a Agent) isEndedBy(end native.Mark) bool {
	if end.Reason == native.MarkEndOperator {
		return a.IsUnanswered(end)
	}
	return a.isEndOf(end) && !isOwnReason(end.Reason)
}

func (a Agent) isEndOf(end native.Mark) bool {
	return end.State == native.MarkStateEnded && a.HasMark(end.ID)
}

func (f Found) isByAnother(end native.Mark) bool {
	return end.State == native.MarkStateEnded && !f.Expires && !isOwnReason(end.Reason) && end.Reason != native.MarkEndOperator
}

// Notes is the agent once the owner has found an end by somebody else under the key of its mark, whatever stands there by now. It is
// started where that is the end of the present suspend, also where the owner has written that end again and the record does not know it.
// isNew is not set where found holds no such end, or one that the record has.
func (a Agent) Notes(found Found, id string) (noted Agent, isNew bool) {
	end, err := native.DecodeMark(found.Data)
	isOver := err == nil && a.State != AgentRunning && a.isEndedBy(end) && (a.MarkEndedAs == "" || a.IsUnanswered(end))
	if err != nil || !isOver && !a.IsUnanswered(end) && !a.isNews(found, end) {
		return a, false
	}
	if noted = a.Ended(end, id); isOver {
		noted = noted.Start()
	}
	return noted, true
}

func (a Agent) isNews(found Found, end native.Mark) bool {
	return found.isByAnother(end) && !slices.Contains(a.OwedEnds, OwedEnd{end.ID, end.Reason})
}

func isOwnReason(reason string) bool {
	return reason == native.MarkEndResumed || reason == native.MarkEndGaveUp || reason == native.MarkEndDeleted
}

// IsUnanswered reports whether an operator wrote end and the record does not have its time. An operator means the
// session, whatever mark that end names: servers can bring an older one back after a loss, or hold one that nobody can
// decode. Once the record has the time, the end is answered. Servers can show it again under a later suspend, and it
// says nothing about that one.
func (a Agent) IsUnanswered(end native.Mark) bool {
	return end.State == native.MarkStateEnded && end.Reason == native.MarkEndOperator && !end.At.Equal(a.OperatorEndedAt)
}

// HasOpenMark reports whether the owner may have written the open mark in store and does not know it.
func (a Agent) HasOpenMark(store string) bool { return a.OpenID != "" && a.OpenStore == store }

func (a Agent) endOver(end native.Mark, id string) string {
	if end.ID == native.UndecodableMarkID {
		end.ID = ""
	}
	return cmp.Or(a.MarkID, a.OpenID, end.ID, id)
}

// Ended is the agent once end, by somebody else, was found. The owner writes its own end over that one only after this
// (OwnEnd), so an operator's end in the store without its time in the record is one that nobody has answered. id is for the
// end that is owed where neither the record nor end names a mark (endOver).
//
// The end of a mark that the record of an agent at work or away does not name says nothing about the present suspend. It is
// owed beside what the record has. A suspend that has no mark yet is given up for it: that end goes out first.
func (a Agent) Ended(end native.Mark, id string) Agent {
	other := ""
	if end.ID != "" && end.ID == a.OpenID {
		if a.State == AgentRunning {
			other = a.MarkID
		}
		a.MarkID = end.ID
	}
	isOfRecord := a.HasMark(end.ID) || a.State == AgentRunning && cmp.Or(a.MarkID, a.OpenID) == "" && end.ID != native.UndecodableMarkID
	switch {
	case end.Reason == native.MarkEndOperator:
		a.OperatorEndedAt, a.MarkEndedAs = end.At, end.Reason
	case !isOwnReason(end.Reason):
		if owed := (OwedEnd{end.ID, end.Reason}); !slices.Contains(a.OwedEnds, owed) {
			a.OwedEnds = append(slices.Clip(a.OwedEnds), owed)
		}
		if !isOfRecord {
			if a.State == AgentSuspending && !a.isMarkOwed() {
				a = a.Start()
			}
			return a.Hears()
		}
		if !a.isOperatorOwed() {
			a.MarkEndedAs = end.Reason
		}
	}
	a.MarkID, a.OpenID, a.OpenStore = a.endOver(end, id), other, ""
	a.IsMarkOver = false
	return a.Hears()
}

// FirstStep is what an owner does about the first mark of a suspend (Agent.FirstMark).
type FirstStep int

const (
	// FirstWaits is nothing yet: a second look at both answers after SecondLookAfter comes before the mark.
	FirstWaits FirstStep = iota
	// FirstAsks is the record that asks for two looks which find no answer (Agent.AsksRest).
	FirstAsks
	// FirstGivenUp is the record of an agent that goes on working, since an answer to an earlier mark is left.
	FirstGivenUp
	// FirstGoes is the mark, which the record names before (Agent.Opens).
	FirstGoes
)

// FirstMark is the one rule for the first mark of a suspend: whether it may go over found, which a look at the key of the mark
// has found. left is what a look at both answers has found after that, and before is an earlier one at least SecondLookAfter
// ago, else nil. goesSoon says that the end which found shows has little time left. next is the record to save where the step
// is FirstAsks or FirstGivenUp, and the record as it is otherwise.
//
// The record can be from before a suspend that an answer is about. A service that still has one gives the new mark no answer,
// or does not find the end of the last one. So the mark goes out only once two looks have shown that none is left, and one that
// is left ends the suspend. Where the record says that one can be left, those looks count from when it asks for them.
func (a Agent) FirstMark(found Found, left Left, before *Left, goesSoon bool) (next Agent, step FirstStep) {
	switch drain := left.Judge(before, ""); {
	case drain == DrainLeft:
		next, _ = a.Start().Hears().Clears(found, left, before, true, goesSoon)
		return next, FirstGivenUp
	case a.MayHaveAnswers && a.RestID == "" && left.IsNone():
		return a.AsksRest(), FirstAsks
	case drain == DrainAgain:
		return a, FirstWaits
	default:
		return a, FirstGoes
	}
}

// Opens is the record that names id, the mark that its owner is about to write in store. at is the time of the first mark
// of the suspend.
func (a Agent) Opens(id, store string, at time.Time) Agent {
	a.OpenID, a.OpenStore = id, store
	if a.SuspendedAt.IsZero() {
		a.SuspendedAt = at.UTC().Truncate(time.Millisecond)
	}
	return a.Hears()
}

// Unmarked is the agent once store has refused its mark for good.
func (a Agent) Unmarked(store string) Agent {
	a.UnmarkedIn = store
	return a
}

// Clears is the record of an agent that runs and is owed no end once a look at both answers has found left, after one at the
// key of the mark that has found found. before is an earlier look at both at least SecondLookAfter ago, else nil. isWhole says
// that both could be read, and goesSoon that the end which found shows has little time left. isChanged is false where the
// record stays as it is.
//
// A service keeps its answer, and tells of mail that waits, until it finds the end of the mark that the answer names. That end
// can have gone, or a later mark have taken its place, before anybody read it. So the owner owes the end of that mark once
// more, and also where that end would go soon (Owes). The answer to the end that is there goes first. A look that failed says
// nothing of an answer to that end, so then only that one counts.
//
// The first look that finds neither answer has the record ask for two more (AsksRest). The agent is at rest once those have
// found none (Rest).
func (a Agent) Clears(found Found, left Left, before *Left, isWhole, goesSoon bool) (next Agent, isChanged bool) {
	if a.State != AgentRunning || a.ReportID != "" || a.isOwedEnd() || !a.MayHaveAnswers {
		return a, false
	}
	mark, _ := native.DecodeMark(found.Data)
	id := left.MarkID(a.EndID(), mark.ID)
	isThere := id != "" && id == mark.ID && mark.State == native.MarkStateEnded
	switch drain := left.Judge(before, a.EndID()); {
	case left.IsNone():
		if !isWhole {
			return a, false
		}
		if a.RestID != "" && drain == DrainDone {
			return a.Rest(), true
		}
		return a.AsksRest(), a.RestID == ""
	case !isWhole && (id == "" || id != a.EndID()), isWhole && drain == DrainAgain, id == "" || isThere && !goesSoon:
		return a.Hears(), a.RestID != ""
	default:
		return a.Owes(id, isThere), true
	}
}

// EndStep is what an owner does about an end of its own (OwnEnd).
type EndStep int

const (
	// EndWaits is nothing: no end may go out.
	EndWaits EndStep = iota
	// EndNeedsAnswers is a look at both answers, which the rule needs to go on.
	EndNeedsAnswers
	// EndLooksAgain is a second look at them after SecondLookAfter.
	EndLooksAgain
	// EndStays is nothing, since the key shows the last end that the owner has written, and an answer waits for it. One that
	// goes by its age soon is owed again (EndOwes).
	EndStays
	// EndOwes is the record that owes the end which the key shows, since an answer waits for it (Agent.Owes).
	EndOwes
	// EndGoes is the owner's own end written over what was found.
	EndGoes
)

// Ending is what OwnEnd says: the step, the id of the mark that it is about, and the reason of an end that goes out. The id is
// empty for an end over a value whose mark nobody can name: it takes a new one.
type Ending struct {
	Step   EndStep
	ID     string
	Reason string
}

// OwnEnd is the one rule for an end that the owner of the agent writes itself: whether it may go over found, which a look at
// the key of the mark has found, and under which id. left is what a look at both answers has found, nil before there was
// one, and before is an earlier one at least SecondLookAfter ago, else nil. goesSoon says that the end which found shows has
// little time left.
//
// No end goes out unless the agent runs, nor while the record waits for a report. The agent can sleep then under a mark that
// the record does not name, and a look can bring any value in the place of that mark. An agent that its owner deletes gives
// no report (Delete).
//
// An answer goes only with the end that names its mark, and the key holds one value. So over a mark that stands goes the end
// of the record's own mark, whichever stands there. The end of another mark is replaced only once two looks have shown that
// no answer waits for it. Where one does, the owner owes that end first.
//
// An end by somebody else is written again in its place, before any other. An end that is there under the id that is owed keeps
// its reason, and the record has the reason of one by somebody else that is gone. An operator's is none of those, since in the
// store it always means an end that no owner has answered. A suspend is given up where its agent has never been frozen.
func (a Agent) OwnEnd(found Found, left, before *Left, goesSoon bool) Ending {
	if a.State != AgentRunning || a.ReportID != "" {
		return Ending{Step: EndWaits}
	}
	mark, err := native.DecodeMark(found.Data)
	isKnown := err == nil && found.Data != nil
	id, reason := a.nextEnd()
	if id == "" && isKnown && mark.State == native.MarkStateStands {
		id = mark.ID
	}
	goes := Ending{EndGoes, id, reason}
	isUnanswered := a.isOperatorOwed() && !isOwnReason(mark.Reason)
	isSame := mark.State == native.MarkStateEnded && mark.ID == id && mark.Reason != native.MarkEndOperator && !a.owesEndOf(id) && !isUnanswered
	if isKnown && (found.isByAnother(mark) || isSame) {
		return Ending{EndGoes, mark.ID, mark.Reason}
	}
	if !isKnown || mark.State != native.MarkStateEnded || mark.ID == id || mark.ID == native.UndecodableMarkID {
		return goes
	}
	switch {
	case left == nil:
		return Ending{Step: EndNeedsAnswers, ID: mark.ID}
	case left.MarkID(mark.ID) == mark.ID && a.IsMarkOver && mark.ID == a.MarkID && !goesSoon:
		return Ending{Step: EndStays, ID: mark.ID}
	case left.MarkID(mark.ID) == mark.ID:
		return Ending{Step: EndOwes, ID: mark.ID}
	case before == nil || !left.Equal(*before):
		return Ending{Step: EndLooksAgain, ID: mark.ID}
	default:
		return goes
	}
}

func (a Agent) owesEndOf(id string) bool {
	return slices.ContainsFunc(a.OwedEnds, func(owed OwedEnd) bool { return owed.ID == id })
}

func (a Agent) reasonOf(id string) string {
	for _, owed := range a.OwedEnds {
		if owed.ID == id {
			return owed.As
		}
	}
	switch {
	case a.HasMark(id) && a.MarkEndedAs != "" && a.MarkEndedAs != native.MarkEndOperator:
		return a.MarkEndedAs
	case a.IsDeleted:
		return native.MarkEndDeleted
	case a.HasMark(id) && !a.SuspendedAt.IsZero():
		return native.MarkEndGaveUp
	default:
		return native.MarkEndResumed
	}
}

// Over is the agent once the store has taken the owner's own end of the mark with id, with this reason (ActEnd). No mark of
// the agent stands from then on, and no write that is under way lands any more. Where that was an end by somebody else beside
// one that the owner owes for its own mark, that one is still owed. So it is where an operator has ended that mark as well: only an
// end with a reason of the owner's own answers that one. The record goes on naming the other mark of the suspend, since an answer to
// that one can still wait for its end.
func (a Agent) Over(id, reason string) Agent {
	own := cmp.Or(a.MarkID, a.OpenID)
	isDebtAlone := a.isOperatorOwed() && !isOwnReason(reason)
	if id != native.UndecodableMarkID && (own == "" || own == id) && !isDebtAlone {
		if id == a.OpenID {
			a.OpenID = ""
		}
		a.MarkID, a.OpenStore, a.IsMarkOver = id, "", true
	}
	a.OwedEnds = slices.DeleteFunc(slices.Clone(a.OwedEnds), func(owed OwedEnd) bool { return owed == OwedEnd{id, reason} })
	if len(a.OwedEnds) == 0 {
		a.OwedEnds = nil
	}
	a.FoundID, a.FoundNumber, a.ReportID = "", 0, ""
	return a.Hears()
}

// Adopts is the record of an agent that runs once a mark stands that the record does not name (ActAdopt). The record can have
// come back from before a suspend that is still under way, so the owner ends that mark only once the agent has reported
// back after this (ReportBack). A look can also show a mark that ended long ago, from a server that is behind. So the agent
// is neither started nor given a new mark, and what the owner owes for the mark that the record has goes on. An agent that its
// owner deletes gives no report, so that end is owed at once.
func (a Agent) Adopts(found Found) Agent {
	if mark, err := native.DecodeMark(found.Data); err == nil && mark.ID != native.UndecodableMarkID {
		return a.finds(mark.ID, 0)
	}
	return a.finds(native.UndecodableMarkID, found.Revision)
}

func (a Agent) finds(id string, number uint64) Agent {
	if a.FoundID, a.FoundNumber = id, number; a.IsDeleted {
		return a.Hears()
	}
	return a.Hears().asks()
}

func (a Agent) hasFound(id string, found Found) bool {
	return id == a.FoundID && (id != native.UndecodableMarkID || found.Revision == a.FoundNumber)
}

// FoundSuspended is the record of the agent once the owner's runtime shows it suspended. Where no suspend of the record
// explains that, the record is from before that suspend, or a suspend from before the record has only now taken effect.
// Nothing in the store has to tell of it, since the mark can be lost as well. So the owner starts such an agent. It also
// starts one again that it has started before: no report from before that second start counts. "Suspending" explains no
// suspended agent, since the owner suspends one only once the record says so.
//
// An end by somebody else stays recorded. Without one the agent gets a mark again until it has reported back, under a new
// id: the owner's own end of the last suspend says nothing about this one. An answer to a mark that the record does not know
// can be left as well.
func (a Agent) FoundSuspended() Agent {
	if a.IsDeleted || a.State == AgentSuspended {
		return a
	}
	a = a.leavesSuspending()
	if a.State == AgentRunning && a.IsMarkOver && a.MarkEndedAs == "" {
		a = a.withoutMark()
	}
	if a.OpenStore == "" {
		a.OpenID = ""
	}
	a.State = AgentStarting
	return a.Hears().asks()
}

func (a Agent) leavesSuspending() Agent {
	if a.State == AgentSuspending && a.OpenID != "" {
		a.MarkID, a.MarkStore, a.OpenID, a.OpenStore = a.OpenID, "", "", ""
	}
	return a
}

// FoundHeld is the record of the agent once the owner's runtime shows it suspended while the owner's program itself keeps it so
// for something else, as for maintenance. That explains an agent at work for which no end of the owner's can go out: its record
// names no mark, or waits for a report. The mark of any other one would end while the agent sleeps under it, as where the
// record has come back as suspending and the suspend is given up. So such an agent counts as found suspended (FoundSuspended),
// and the program starts it once it no longer keeps it.
//
// So does one whose mark is over while its record is not at rest: the store can have lost that end, and then the owner would
// write it again over the mark while the agent sleeps. Such an agent can get a new mark, which keeps its role until the agent
// is back and has reported.
func (a Agent) FoundHeld() Agent {
	if a.State == AgentRunning && (a.ReportID != "" || cmp.Or(a.MarkID, a.OpenID, a.FoundID) == "") {
		return a
	}
	return a.FoundSuspended()
}

// Marked is the agent once its open mark stands (ActMarked). One that is not suspending is started in the same change, since
// that mark was written again after a loss.
func (a Agent) Marked() Agent {
	a.MarkID, a.MarkStore, a.OpenID, a.OpenStore = a.OpenID, a.OpenStore, "", ""
	if a.State == AgentSuspending {
		return a
	}
	return a.Start()
}

// AllowsComplete reports whether the owner's complete key may name store as far as this agent goes. From then on, a
// missing mark keeps no role. So the agent works, somebody has ended its mark, its mark was found standing in store, or
// store has refused it for good. The one mark of an agent that is suspending counts from when the record names it, since
// an answer can freeze the agent on it. Any other open mark says nothing, since a look at a server that was behind can have
// opened it beside the one that stands.
func (a Agent) AllowsComplete(store string) bool {
	switch {
	case a.State == AgentRunning, a.MarkEndedAs != "", a.UnmarkedIn == store, a.MarkStore == store:
		return true
	case a.State == AgentSuspending:
		return a.EndID() == "" || a.OpenStore == store
	default:
		return false
	}
}

// Suspend is the record of the agent once its owner wants to suspend it. Only one that is at rest changes: while the end
// of its last mark is owed, no new suspend begins, since the record could then lose that mark. Nor does one while an
// answer to that mark is left: the service would give the new mark no answer, or not find the end of the last one. So
// the owner reads the state that comes back, and asks again later where it is not AgentSuspending.
func (a Agent) Suspend() Agent {
	if a.IsAtRest() && !a.IsDeleted {
		a.State = AgentSuspending
	}
	return a
}

// Keep is the record of the agent once the owner has kept found, an answer of this kind that says that nothing waits. The
// second of the two answers freezes the agent in the same change.
func (a Agent) Keep(kind string, found Found) Agent {
	if kind == native.MarkKindRoles {
		a.Roles = found
	} else {
		a.Mail = found
	}
	if a.State == AgentSuspending && a.Mail.Data != nil && a.Roles.Data != nil {
		a.State = AgentSuspended
	}
	return a
}

// Delete is the record of the agent once its owner deletes it: the loop then ends its mark and starts nothing. The owner
// removes the record only once it is at rest (IsAtRest). Without the record nobody would know that a mark is owed its
// end, and a mark that the owner's reader cannot bring would stand for good.
func (a Agent) Delete() Agent {
	a = a.leavesSuspending()
	a.State, a.IsDeleted, a.ReportID = AgentRunning, true, ""
	return a
}

// Start is the record of the agent once it has to work: one that is suspended is started, and one that is still
// suspending goes on working, as when its owner gives the suspend up.
func (a Agent) Start() Agent {
	switch a.State {
	case AgentSuspending:
		a = a.leavesSuspending()
		a.State = AgentRunning
	case AgentSuspended:
		a.State = AgentStarting
		return a.asks()
	}
	return a
}

func (a Agent) asks() Agent {
	a.ReportID = NewID(rand.Reader)
	return a
}

// ReportBack is the record of the agent once it has reported back: the read service has answered a call that the agent sent
// after the owner had read the record with this ReportID and, where the owner starts the agent, after that start. A report to
// another question changes nothing. The agent is not at rest by that, since answers to a mark that its record had
// forgotten can be left.
func (a Agent) ReportBack(id string) Agent {
	if id == "" || id != a.ReportID {
		return a
	}
	if a.State == AgentStarting {
		a.State, a.UnmarkedIn, a.SuspendedAt = AgentRunning, "", time.Time{}
	}
	a.ReportID = ""
	return a.Hears()
}

// Act is what an owner does about an agent after one look. It makes each change of its record on the
// condition that the record still is the one that was judged.
type Act int

const (
	// ActNone is nothing.
	ActNone Act = iota
	// ActLookAgain is a second look at the key after SecondLookAfter, judged with what this one found.
	ActLookAgain
	// ActKeep is the answer kept in the record (Agent.Keep).
	ActKeep
	// ActMark is a mark written on the number that was found. The record names it as its open one before: under a new
	// id, or under that of the open mark where the record has one in this store. The first one of a suspend goes out only
	// where Agent.FirstMark allows it.
	ActMark
	// ActMarked is the open mark in force (Agent.Marked), since a look or an answer to it says that the store has taken
	// it. An agent that is not suspending is started in the same change.
	ActMarked
	// ActEnd is the owner's own end written over what was found (Agent.OwnEnd), and kept once the store has taken it
	// (Agent.Over). A look proves no end by itself: a server can be behind, or unable to read a mark, and then the store
	// refuses the write.
	ActEnd
	// ActAdopt is a mark noted in the record that does not name it (Agent.Adopts). Where the owner has no such agent any
	// more, the mark is ended instead.
	ActAdopt
	// ActStart is a suspended agent started. One that is suspending goes on working, and one that is
	// starting already is not started again.
	ActStart
	// ActEnded is that end kept (Agent.Ended), in the change that starts the agent (ActStart).
	ActEnded
	// ActClear is a look at both answers of an agent that runs and is owed no end while an answer can be left
	// (Agent.Clears). One that is left names a mark whose end its service has not found. The owner owes that end
	// (Agent.Owes), and once none is left the agent is at rest (Agent.Rest).
	ActClear
	// ActAnswer is an end by somebody else kept in the record (Agent.Ended), where the agent runs or a mark would go over that
	// end. The owner owes its own write of that end from then on.
	ActAnswer
	// ActHear is an answer noted in a record that would not wait for its end otherwise (Agent.Hears). For an agent that runs, a
	// look at its mark follows.
	ActHear
)

func (a Act) String() string {
	switch a {
	case ActNone:
		return "none"
	case ActLookAgain:
		return "look again"
	case ActKeep:
		return "keep"
	case ActMark:
		return "mark"
	case ActMarked:
		return "marked"
	case ActEnd:
		return "end"
	case ActAdopt:
		return "adopt"
	case ActStart:
		return "start"
	case ActEnded:
		return "ended"
	case ActClear:
		return "clear"
	case ActAnswer:
		return "answer"
	case ActHear:
		return "hear"
	default:
		return fmt.Sprintf("Act(%d)", int(a))
	}
}

// JudgeMark judges what the owner found under the key of the agent's mark. The owner has found it before it read the
// record.
//
// store is the identity of the store of marks that is there now. A mark that was set in another one is lost, also
// where a server that is behind still shows it. store is empty where nobody could read the identity, and no mark counts
// as lost then.
//
// before is what the owner found in an earlier look, else nil. For an agent that runs, and for one that is suspending
// under a mark that it has, that is the look at least SecondLookAfter ago for which it was told ActLookAgain. For each
// other one, it is the look at least SecondLookAfter ago whose write the store refused because the key had changed. No
// other refusal says anything about the key. Told ActStart then, the owner first tries once more to write the mark of an
// agent that is not suspending: only a key that holds nothing twice and refuses both writes holds a value that nobody can
// read, and the owner does without that mark.
//
// An agent that is suspending has one mark, which the process that has opened it writes once. It can have landed, been
// answered and been lost, and after a second write that answer would freeze the agent over mail that came in between. So
// the suspend is given up where that mark is lost, or where two looks do not show it. The open mark of any other agent is
// written again under the same id: such an agent is started once that mark stands, and no answer freezes it.
func (a Agent) JudgeMark(store string, found Found, before *Found) Act {
	mark, err := native.DecodeMark(found.Data)
	isKnown := found.Data != nil && err == nil
	switch {
	case a.State == AgentRunning:
		return a.judgeOwedEnd(found, isKnown, mark, before)
	case a.MarkEndedAs != "" && !(isKnown && a.IsUnanswered(mark)):
		return ActNone
	case isKnown && a.isEndedBy(mark):
		return ActEnded
	case isKnown && mark.State == native.MarkStateStands && a.stands(mark.ID, store):
		if mark.ID == a.OpenID && store != "" {
			return ActMarked
		}
		return ActNone
	case a.State == AgentSuspending && a.EndID() != "":
		if isLost := store != "" && store != cmp.Or(a.OpenStore, a.MarkStore); !isLost && (before == nil || !found.Equal(*before)) {
			return ActLookAgain
		}
		return ActStart
	case found.Data == nil && before != nil && before.Data == nil:
		return ActStart
	case a.isNews(found, mark):
		return ActAnswer
	default:
		return ActMark
	}
}

func (a Agent) stands(id, store string) bool {
	in := a.MarkStore
	if id == a.OpenID {
		in = a.OpenStore
	}
	return a.HasMark(id) && (store == "" || in == store)
}

func (a Agent) judgeOwedEnd(found Found, isKnown bool, mark native.Mark, before *Found) Act {
	isEnded := isKnown && mark.State == native.MarkStateEnded
	isStanding := found.Data != nil && !isEnded
	id := native.UndecodableMarkID
	if isKnown {
		id = mark.ID
	}
	switch {
	case isStanding && !a.HasMark(id) && !a.hasFound(id, found):
		return ActAdopt
	case isEnded && a.IsUnanswered(mark), a.isNews(found, mark):
		return ActAnswer
	case a.OwnEnd(found, nil, nil, false).Step == EndWaits:
		return ActNone
	case isStanding:
		return ActEnd
	case a.IsOver():
		return ActClear
	case !a.isOwedEnd():
		return ActNone
	case isEnded, before != nil && found.Equal(*before):
		return ActEnd
	default:
		return ActLookAgain
	}
}

// JudgeAnswer judges what the owner found under the key of an answer: fan-out's for native.MarkKindMail, and the role
// service's for native.MarkKindRoles. before is what it found in the look for which it was told ActLookAgain, else nil.
func (a Agent) JudgeAnswer(kind string, found Found, before *Found) Act {
	answer, err := DecodeAnswer(kind, found.Data)
	if err == nil && a.State != AgentRunning && a.OpenID != "" && answer.ID == a.OpenID {
		return ActMarked
	}
	isLeft := found.isAnswer(kind)
	if isLeft && (!a.MayHaveAnswers || a.RestID != "") {
		return ActHear
	}
	kept := a.Mail
	if kind == native.MarkKindRoles {
		kept = a.Roles
	}
	switch a.State {
	case AgentSuspending:
		switch {
		case found.Data == nil || err != nil || answer.ID != a.MarkID:
			return ActNone
		case answer.State == native.AnswerStateNone:
			return ActKeep
		default:
			return ActStart
		}
	case AgentSuspended:
		isOlder := found.Data == nil || found.Revision < kept.Revision
		switch {
		case found.Equal(kept):
			return ActNone
		case isOlder && (before == nil || !found.Equal(*before)):
			return ActLookAgain
		default:
			return ActStart
		}
	default:
		if a.IsOver() && !isLeft {
			return ActClear
		}
		return ActNone
	}
}
