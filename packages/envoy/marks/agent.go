package marks

import (
	"bytes"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// SecondLookAfter is how long an owner waits at least before it looks again at an answer for which it was
// told ActLookAgain: a server that was behind has caught up by then.
const SecondLookAfter = 5 * time.Second

// Found is what an owner found under one of its keys, by a look or from its reader: the bytes, nil where
// it found nothing, and the number on which its next write of the key is conditional. Any server can answer
// a look, so an owner can find an older value, and nothing for a value that the server cannot read.
type Found struct {
	Data     []byte
	Revision uint64
}

func (f Found) equal(other Found) bool {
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

func (s AgentState) String() string {
	switch s {
	case AgentRunning:
		return "running"
	case AgentSuspending:
		return "suspending"
	case AgentSuspended:
		return "suspended"
	case AgentStarting:
		return "starting"
	default:
		return fmt.Sprintf("AgentState(%d)", int(s))
	}
}

// Agent is what an owner's record holds of one agent. MarkID is the id of its mark, and IsMarkOver says that
// the owner has seen this mark ended. An agent that runs with a mark that is not over is owed its end. Mail and
// Roles are the answers "nothing waits" to this mark that the owner has kept, and on which it froze the agent.
type Agent struct {
	State       AgentState
	MarkID      string
	IsMarkOver  bool
	Mail, Roles Found
}

// IsAtRest reports whether the owner has nothing to look at for the agent: it runs, and no mark is owed its end.
func (a Agent) IsAtRest() bool {
	return a.State == AgentRunning && (a.MarkID == "" || a.IsMarkOver)
}

// Suspend is the record of the agent once its owner wants to suspend it. Only one that runs changes.
func (a Agent) Suspend() Agent {
	if a.State != AgentRunning {
		return a
	}
	return Agent{State: AgentSuspending}
}

// Start is the record of the agent once it has to work: one that is suspended is started, and one that is still
// suspending goes on working, as when its owner gives the suspend up.
func (a Agent) Start() Agent {
	switch a.State {
	case AgentSuspending:
		a.State = AgentRunning
	case AgentSuspended:
		a.State = AgentStarting
	}
	return a
}

// ReportBack is the record of the agent once it has reported back after its start: the read service has answered
// a call that the agent sent after it. Only one that is starting changes.
func (a Agent) ReportBack() Agent {
	if a.State == AgentStarting {
		a.State = AgentRunning
	}
	return a
}

// Act is what an owner does about an agent after one look. It makes each change of its record on the
// condition that the record still is the one that was judged.
type Act int

const (
	// ActNone is nothing.
	ActNone Act = iota
	// ActLookAgain is a second look at the key after SecondLookAfter, judged with what this one found.
	ActLookAgain
	// ActKeep is the answer kept in the record. An owner that has kept both freezes the agent in the same
	// change.
	ActKeep
	// ActMark is the mark written under a new id, on the number that was found. The record of an agent that is
	// suspending takes the id first, without the answers to the old one, and each other record once the
	// store has taken the mark. Such an agent is then started.
	ActMark
	// ActEnd is the mark ended.
	ActEnd
	// ActStart is a suspended agent started. One that is suspending goes on working, and one that is
	// starting already is not started again.
	ActStart
	// ActOver is IsMarkOver set, and ActStart.
	ActOver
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
	case ActEnd:
		return "end"
	case ActStart:
		return "start"
	case ActOver:
		return "over"
	default:
		return fmt.Sprintf("Act(%d)", int(a))
	}
}

// JudgeMark judges what the owner found under the key of the agent's mark. The owner has found it before it
// read the record. refused is what it found in the look before, where the store refused the write that
// followed, else nil: a key that holds nothing twice and takes no write holds a value that nobody can read,
// and the owner then does without the mark.
func (a Agent) JudgeMark(found Found, refused *Found) Act {
	mark, err := native.DecodeMark(found.Data)
	isKnown := found.Data != nil && err == nil
	switch {
	case a.State == AgentRunning:
		if found.Data == nil || isKnown && mark.State == native.MarkStateEnded {
			return ActNone
		}
		return ActEnd
	case a.IsMarkOver:
		return ActNone
	case isKnown && mark.ID == a.MarkID:
		if mark.State == native.MarkStateEnded {
			return ActOver
		}
		return ActNone
	case found.Data == nil && refused != nil && refused.Data == nil:
		return ActStart
	default:
		return ActMark
	}
}

// JudgeMail judges what the owner found under the key of fan-out's answer. before is what it found in the
// look for which it was told ActLookAgain, else nil.
func (a Agent) JudgeMail(found Found, before *Found) Act { return a.judgeAnswer(a.Mail, found, before) }

// JudgeRoles judges the role service's answer as JudgeMail does fan-out's.
func (a Agent) JudgeRoles(found Found, before *Found) Act {
	return a.judgeAnswer(a.Roles, found, before)
}

func (a Agent) judgeAnswer(kept, found Found, before *Found) Act {
	switch a.State {
	case AgentSuspending:
		answer, err := native.DecodeAnswer(found.Data)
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
		case found.equal(kept):
			return ActNone
		case isOlder && (before == nil || !found.equal(*before)):
			return ActLookAgain
		default:
			return ActStart
		}
	default:
		return ActNone
	}
}
