package rolelease

import (
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The modes of a send. A connected_only one needs a running agent and leaves nothing behind.
const (
	ModeOrdinary      = "ordinary"
	ModeConnectedOnly = "connected_only"
)

// The results of a send. SendEnded answers a repeat whose message has ended meanwhile without a receipt.
// No outcome holds SendUnavailable or SendEnded as its answer.
const (
	SendDelivered   = "delivered"
	SendStored      = "stored"
	SendRefused     = "refused"
	SendUnavailable = "unavailable"
	SendEnded       = "ended"
)

// The reasons of a refused send.
const (
	SendUnclaimed       = "unclaimed"
	SendHolderLapsed    = "holder_lapsed"
	SendSessionStopped  = "session_stopped"
	SendNotInProject    = "topic_not_in_project"
	SendForbiddenMode   = "forbidden_mode"
	SendNoSourceSession = "no_source_session"
	SendTooLarge        = "too_large"
)

// SendInput is a send with what the stores say about it and its role. Found says that the copy is in the
// mailbox already, which has to be looked for before a refusal counts. KnowsStored is a daemon that can read
// SendStored for a suspended holder: every other caller knows that answer from any holder that is away.
// Recorded is the outcome of the copy that the send is decided for. First is nil for the message's first
// copy. For a new copy that a repeat was decided anew for (Send), First is the outcome of the first copy
// that names the new copy: its ReadBefore lists the sessions whose receipts confirmed the copies before.
type SendInput struct {
	Facts
	By          Caller
	Copy        CopyRecord
	Mode        string
	Delivery    Delivery
	KnowsStored bool
	TooLarge    bool
	Found       bool
	Recorded    *Outcome
	First       *Outcome
	Mailbox     string
	Public      Public
}

// Delivery is how the payload of a message asks to be given to the holder. Mode is empty if it asks in a form
// that cannot be read, and no holder takes that.
type Delivery struct {
	Asked bool
	Mode  string
}

// SendAnswer is the answer of a send.
type SendAnswer struct {
	Result       string
	Reason       string
	Holder       *AnswerHolder
	RetryAfterMs uint64
}

// AnswerHolder is the holder at the time of the answer.
type AnswerHolder struct {
	Session string
	Process string
	State   native.HolderState
	Epoch   uint64
}

// SendDecision is the answer of a send and what has to be written before it is given: the copy, then
// Record under the copy's id. A decision with Renew decides none of that: the send is decided again for
// the copy named RenewedCopyID(the id of the first copy, Renew), with the outcome of that copy, and with a
// First that names that copy with Renewed and ReadBefore. ReadBefore is the list of the first copy's outcome
// with the session whose receipt confirmed the copy that the new copy takes the place of. FromFirst says
// that the answer is the one of First, and so speaks of the first copy.
type SendDecision struct {
	Answer     SendAnswer
	Store      bool
	Record     *Outcome
	Renew      uint64
	ReadBefore []string
	FromFirst  bool
}

// Send decides one send. It is delivered if a running agent holds the role, is not suspended, and sees
// the message as far as its lease says. A message that is in the mailbox already is never refused.
//
// A repeat gets the answer of its outcome, as long as the mailbox is the one that the outcome was written
// for, but for one case. If a session's receipt confirmed the copy, and the role is now held by nobody or by
// a session that confirmed no copy of the message, the repeat is decided anew for the role as it is now.
// Then Renew is the epoch of that receipt, and the send is decided again for a new copy with an id and an
// outcome of its own (RenewedCopyID). So a session that claims the role after the receipt of another one
// gets the message once, and a repeat after that hears the answer of the new copy. A repeat whose copy is
// still in the mailbox hears the answer of its outcome, so the next holder reads the one copy that is there.
// So does a repeat while the role is held by a session that confirmed a copy of the message, also under a
// later epoch, after it gave the role back and claimed it again.
//
// The decision for a new copy records an outcome only where the copy is stored or delivered. A refusal,
// for example while nobody holds the role, is not recorded and so does not stay with the message: a
// later repeat is decided anew again. A new copy that has no outcome yet is not decided while a session
// that confirmed a copy before holds the role: the repeat hears the answer of the first copy.
//
// A send through a listener whose ceiling leaves the role's project out is refused before all of that and
// leaves no outcome. Else such a listener could settle what a session hears of a message that it never sent.
func Send(in SendInput) SendDecision {
	if !in.By.Reaches(in.Lease.Role.Project) {
		return SendDecision{Answer: refuseSend(SendNotInProject, nil)}
	}
	var answer SendAnswer
	recorded := in.Recorded != nil && in.Recorded.Mailbox == in.Mailbox
	switch in.By.Sees(in.Lease.Role.Project, in.Public) {
	case Unknown:
		return SendDecision{Answer: sendLater()}
	case No:
		answer = refuseSend(SendNotInProject, nil)
	default:
		var readBefore []string
		if in.First != nil {
			readBefore = in.First.ReadBefore
		}
		if recorded {
			if epoch := in.Recorded.renewsAfter(in.Held(), readBefore); epoch != 0 {
				readers := slices.Clone(readBefore)
				if !slices.Contains(readers, in.Recorded.ConfirmedBy) {
					readers = append(readers, in.Recorded.ConfirmedBy)
				}
				return SendDecision{Renew: epoch, ReadBefore: readers}
			}
			return SendDecision{Answer: in.Recorded.repeat()}
		}
		if in.First != nil && in.Held().byOneOf(readBefore) {
			return SendDecision{Answer: in.First.repeat(), FromFirst: true}
		}
		answer = in.choose()
	}
	if answer.Result == SendUnavailable {
		return SendDecision{Answer: answer}
	}
	if answer.Result == SendRefused && in.Found {
		answer = SendAnswer{Result: SendStored}
	}
	d := SendDecision{Answer: answer, Store: answer.Result != SendRefused && !in.Found}
	if !recorded && (in.First == nil || answer.Result != SendRefused) {
		d.Record = &Outcome{Answer: answer, Mailbox: in.Mailbox}
	}
	return d
}

func (in SendInput) choose() SendAnswer {
	if in.Mode != ModeOrdinary && in.Mode != ModeConnectedOnly {
		return refuseSend(SendForbiddenMode, nil)
	}
	held := in.Held()
	answer := in.await(held)
	if held.takes() == Yes {
		answer = SendAnswer{Result: SendStored}
		if holderSees(in.Copy.Mentions, *held.Holder, in.Public) == Yes {
			answer = SendAnswer{Result: SendDelivered, Holder: in.answerHolder(held)}
		}
	}
	switch taken := answer.Result == SendStored || answer.Result == SendDelivered; {
	case taken && held.Holds == Yes && in.Presence.Takes.lacks(in.Delivery):
		return refuseSend(SendForbiddenMode, nil)
	case taken && in.TooLarge:
		return refuseSend(SendTooLarge, nil)
	}
	return answer
}

func (m Modes) lacks(d Delivery) bool { return m.Known && d.Asked && !slices.Contains(m.Names, d.Mode) }

func (in SendInput) await(held Held) SendAnswer {
	switch {
	case in.Copy.From.Kind != CallerDaemon && in.Mode == ModeOrdinary && !in.Copy.From.nobody():
		return SendAnswer{Result: SendStored}
	case held.takes() == Unknown, held.Holds == No && in.justLost():
		return sendLater()
	case in.Copy.From.nobody():
		return refuseSend(SendNoSourceSession, nil)
	case in.Mode == ModeConnectedOnly:
		return refuseSend(SendSessionStopped, in.answerHolder(held))
	case held.Holds == No:
		return refuseSend(SendUnclaimed, nil)
	case held.Holds == Unknown, in.KnowsStored && held.Suspended == Unknown:
		return sendLater()
	case in.KnowsStored && held.Suspended == Yes:
		return SendAnswer{Result: SendStored}
	}
	return refuseSend(SendHolderLapsed, in.answerHolder(held))
}

func (h Held) takes() Answer {
	switch {
	case h.Holds != Yes, h.ByKey, h.Suspended == Yes:
		return No
	case h.State == "":
		return Unknown
	case h.State == native.HolderLive:
		return Yes
	}
	return No
}

func (in SendInput) answerHolder(held Held) *AnswerHolder {
	if held.Holds != Yes {
		return nil
	}
	h := in.tell(held, in.By.hearsHolders(), in.Public)
	if h == nil {
		return nil
	}
	return &AnswerHolder{Session: h.Session, Process: h.ClientInstanceID, State: h.HolderState, Epoch: held.Epoch}
}

func refuseSend(reason string, holder *AnswerHolder) SendAnswer {
	return SendAnswer{Result: SendRefused, Reason: reason, Holder: holder}
}

func sendLater() SendAnswer {
	return SendAnswer{Result: SendUnavailable, RetryAfterMs: native.RoleUnavailableRetryMS}
}
