package rolelease

import (
	"cmp"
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

// The reasons of a refused send. No outcome holds SendKeyTaken.
const (
	SendKeyTaken        = "key_taken"
	SendUnclaimed       = "unclaimed"
	SendHolderLapsed    = "holder_lapsed"
	SendSessionStopped  = "session_stopped"
	SendNotInProject    = "topic_not_in_project"
	SendForbiddenMode   = "forbidden_mode"
	SendNoSourceSession = "no_source_session"
	SendTooLarge        = "too_large"
)

// SendInput is a send with what the stores say about it and its role. Found says that the copy is in the
// mailbox already, which has to be looked for before a refusal counts. Words is WordsOf the message and EventID its
// event id, which Dispatch makes anew for each try. There and ThereEventID are those of the copy that was found,
// or empty where it is the message itself or nobody can read it.
// Recorded is the outcome of the copy that the send is decided for. First is nil for the message's first
// copy. For a new copy that a repeat was decided anew for (Send), First is the outcome of the first copy
// that names the new copy: its ReadBefore lists the sessions whose receipts confirmed the copies before.
type SendInput struct {
	Facts
	By           Caller
	Copy         CopyRecord
	Mode         string
	Delivery     Delivery
	TooLarge     bool
	Found        bool
	Words        string
	EventID      string
	There        string
	ThereEventID string
	Recorded     *Outcome
	First        *Outcome
	Mailbox      string
	Public       Public
}

// Delivery is how the payload of a message asks to be given to the holder. Mode is empty if it asks in a form
// that cannot be read, and no holder takes that.
type Delivery struct {
	Asked bool
	Mode  string
}

// SendAnswer is the answer of a send. EventID is that of the stored message, and only SendDelivered and
// SendStored have one.
type SendAnswer struct {
	Result       string
	Reason       string
	EventID      string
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

// Send decides one send. It is delivered if a running agent holds the role and sees the message as far as its
// lease says. A repeat gets the answer of its outcome, as long as the mailbox is the one that the outcome was
// written for, and hears of the holder in it only if that session holds the role now and the sender sees it, or if
// the sender sees every holder. A message that is in the mailbox already is never refused, also not when another try of it was.
//
// A repeat hears the answer of its outcome but for one case. If a session's receipt confirmed the copy, and the
// role is now held by nobody or by a session that confirmed no copy of the message, the repeat is decided anew
// for the role as it is now. Then Renew is the epoch of that receipt, and the send is decided again for a new
// copy with an id and an outcome of its own (RenewedCopyID). So a session that claims the role after the
// receipt of another one gets the message once, and a repeat after that hears the answer of the new copy. A
// repeat whose copy is still in the mailbox hears the answer of its outcome, so the next holder reads the one
// copy that is there. So does a repeat while the role is held by a session that confirmed a copy of the
// message, also under a later epoch, after it gave the role back and claimed it again.
//
// The decision for a new copy records an outcome only where the copy is stored or delivered. A refusal,
// for example while nobody holds the role, is not recorded and so does not stay with the message: a
// later repeat is decided anew again. A new copy that has no outcome yet is not decided while a session
// that confirmed a copy before holds the role: the repeat hears the answer of the first copy. The words of
// the first copy's outcome count for a new copy that has no outcome and is not found.
//
// A send through a listener whose ceiling leaves the role's project out is refused before all of that and
// leaves no outcome. Else such a listener could settle what a session hears of a message that it never sent.
//
// A message with other words than the first one under its id is another message, and is refused with SendKeyTaken
// where its sender sees the project. It leaves no outcome, since the one that is there tells of the first message.
// That holds also where the first one was lost with its mailbox: a late receipt of it names an id and a number that a
// copy of the other words could get again.
// A copy that is there decides before an outcome, which another try can have left, but for an outcome whose message
// has ended: the copy beside it is the one that ended, or was stored after that end, and it goes. Dispatch takes a taken key for a
// message that is stored, so it hears of the first one. Dispatch knows the notice of the end by the event id, so a
// repeat hears that of the stored message. Where nobody could read that text it has none, and then this try's counts.
func Send(in SendInput) SendDecision {
	if !in.By.Reaches(in.Lease.Role.Project) {
		return SendDecision{Answer: refuseSend(SendNotInProject, nil)}
	}
	if in.Recorded.EndedIn(in.Mailbox) {
		in.Found, in.There, in.ThereEventID = false, "", ""
	}
	var answer SendAnswer
	recorded := in.Recorded != nil && in.Recorded.Mailbox == in.Mailbox && (in.Recorded.Answer.Result != SendRefused || !in.Found)
	sees, other := in.By.Sees(in.Lease.Role.Project, in.Public), in.otherWords()
	var readBefore []string
	if in.First != nil {
		readBefore = in.First.ReadBefore
	}
	switch {
	case sees == Unknown:
		return SendDecision{Answer: sendLater()}
	case sees == No:
		answer = refuseSend(SendNotInProject, nil)
	case other:
		answer = refuseSend(SendKeyTaken, nil)
	case recorded:
		if epoch := in.Recorded.renewsAfter(in.Held(), readBefore); epoch != 0 {
			readers := slices.Clone(readBefore)
			if !slices.Contains(readers, in.Recorded.ConfirmedBy) {
				readers = append(readers, in.Recorded.ConfirmedBy)
			}
			return SendDecision{Renew: epoch, ReadBefore: readers}
		}
		return SendDecision{Answer: in.named(in.repeat(in.Recorded))}
	case in.First != nil && in.Held().byOneOf(readBefore):
		return SendDecision{Answer: in.repeat(in.First), FromFirst: true}
	default:
		answer = in.choose()
	}
	if other || answer.Result == SendUnavailable {
		return SendDecision{Answer: answer}
	}
	if answer.Result == SendRefused && in.Found {
		answer = SendAnswer{Result: SendStored}
	}
	answer = in.named(answer)
	d := SendDecision{Answer: answer, Store: answer.Result != SendRefused && !in.Found}
	if !recorded && (in.First == nil || answer.Result != SendRefused) {
		d.Record = &Outcome{Answer: answer, Mailbox: in.Mailbox, Words: in.Words}
	}
	return d
}

func (in SendInput) repeat(o *Outcome) SendAnswer {
	answer := o.repeat()
	if answer.Holder == nil {
		return answer
	}
	holder := Holder{Session: answer.Holder.Session}
	if now := in.Held(); now.Holds && now.Holder.Session == holder.Session {
		holder = *now.Holder
	}
	if in.By.seesSession(holder, in.Public) != Yes {
		answer.Holder = nil
	}
	return answer
}

func (in SendInput) otherWords() bool {
	first := ""
	switch {
	case in.By.Kind == CallerDispatch:
		return false
	case in.Found:
		first = in.There
	case in.Recorded != nil:
		first = in.Recorded.Words
	case in.First != nil:
		first = in.First.Words
	}
	return first != "" && first != in.Words
}

func (in SendInput) named(answer SendAnswer) SendAnswer {
	if answer.Result == SendStored || answer.Result == SendDelivered {
		answer.EventID = cmp.Or(in.ThereEventID, answer.EventID, in.EventID)
	}
	return answer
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
	case taken && held.Holds && in.Presence.Takes.lacks(in.Delivery):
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
	case held.takes() == Unknown, !held.Holds && in.justLost():
		return sendLater()
	case in.Copy.From.nobody():
		return refuseSend(SendNoSourceSession, nil)
	case in.Mode == ModeConnectedOnly:
		return refuseSend(SendSessionStopped, in.answerHolder(held))
	case !held.Holds:
		return refuseSend(SendUnclaimed, nil)
	}
	return refuseSend(SendHolderLapsed, in.answerHolder(held))
}

func (h Held) takes() Answer {
	switch {
	case !h.Holds:
		return No
	case h.State == "":
		return Unknown
	case h.State == native.HolderLive:
		return Yes
	}
	return No
}

func (in SendInput) answerHolder(held Held) *AnswerHolder {
	if !held.Holds {
		return nil
	}
	h := in.tell(held, in.By, in.Public)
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
