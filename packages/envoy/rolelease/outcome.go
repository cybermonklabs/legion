package rolelease

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome is what became of a send. Its key is the copy's id, which holds the caller, the message id and the
// role. So the end of a copy finds its outcome by the copy alone. Mailbox is the identity of the mailbox
// stream that the answer was given for: after a loss or a restore the answer counts for nothing. Ended is
// how the message ended, Sequence the copy whose end it was, and EndedAt when that end was written. The
// first end written there stands, so a receipt, a refusal and the copy's age never both end one copy. A
// repeat of a confirmed message hears its first answer, and a repeat of one that ended otherwise hears
// that it ended. Words is WordsOf the message. It is empty where the text was unreadable, and then nobody knows
// its words. An answer whose text was unreadable also has no event id. Sent is nil for a refusal, and where nobody
// knows whom to tell of the end.
type Outcome struct {
	Answer   SendAnswer
	Mailbox  string
	Ended    string
	Sequence uint64
	EndedAt  time.Time
	Words    string
	Sent     *Sent
}

// WordsOf is the digest of what makes two messages under one id the same one, as a listener compares them: the
// role, the summary and the payload. Event ids and times differ at each try.
func WordsOf(to Role, summary, payload string) string {
	return digestOf(sha256.New(), "envoy-role-words-v1", to.Mailbox(), summary, payload)
}

func (o Outcome) repeat() SendAnswer {
	if o.Ended != "" && o.Ended != EndConfirmed {
		return SendAnswer{Result: SendEnded, Reason: o.Ended}
	}
	return o.Answer
}

// EndOutcome is end, the outcome of a message whose copy has ended, with the answer that its sender heard. A copy
// without an outcome, or with a refusal, is one whose answer was lost: the copy itself shows that it was stored,
// under the event id in end's answer. Sent is the one of the copy where end brings it.
func EndOutcome(prev *Outcome, end Outcome) Outcome {
	stored := end.Answer.EventID
	end.Answer = SendAnswer{Result: SendStored}
	if prev != nil && prev.Mailbox == end.Mailbox && prev.Answer.Result != SendRefused {
		end.Answer, end.Sent = prev.Answer, cmp.Or(end.Sent, prev.Sent)
	}
	end.Answer.EventID = cmp.Or(end.Answer.EventID, stored)
	return end
}

// CopyEnd is what the outcome of a message says of one copy of it.
type CopyEnd uint8

const (
	// CopyOpen says that no end stands for the copy in its mailbox, so the first end to be written decides it.
	CopyOpen CopyEnd = iota
	// CopyDecided says that the end stands, and was decided for this copy.
	CopyDecided
	// CopyAgain says that the end stands, and was decided for an earlier copy. A send that had started
	// before that end stored this copy after it, and the copy goes with no second end.
	CopyAgain
	// CopyGone says that the end was decided for a later copy, so this copy was gone before it.
	CopyGone
)

// EndedIn says whether the message ended, and in this mailbox.
func (o *Outcome) EndedIn(mailbox string) bool {
	return o != nil && o.Mailbox == mailbox && o.Ended != ""
}

// EndFor says what the outcome says of the copy with this sequence in this mailbox.
func (o *Outcome) EndFor(mailbox string, sequence uint64) CopyEnd {
	switch {
	case !o.EndedIn(mailbox):
		return CopyOpen
	case o.Sequence == sequence:
		return CopyDecided
	case o.Sequence < sequence:
		return CopyAgain
	}
	return CopyGone
}

type outcomeHolderWire struct {
	Session string             `json:"session"`
	Process string             `json:"process"`
	State   native.HolderState `json:"state"`
	Epoch   uint64             `json:"epoch"`
}

type sentWire struct {
	DedupeKey     string     `json:"dedupe_key"`
	SourceEventID string     `json:"source_event_id,omitempty"`
	Kind          CallerKind `json:"sender_kind"`
	Principal     *string    `json:"sender_principal"`
	Session       *string    `json:"sender_session"`
	NoticeTo      *string    `json:"notice_to"`
	NoticeID      string     `json:"notice_id"`
	NoticeEventID string     `json:"notice_event_id"`
}

type outcomeWire struct {
	V        int                `json:"v"`
	Result   string             `json:"result"`
	Reason   *string            `json:"reason"`
	Holder   *outcomeHolderWire `json:"holder"`
	Mailbox  string             `json:"mailbox"`
	Ended    *string            `json:"ended"`
	Sequence *uint64            `json:"sequence"`
	EndedAt  *int64             `json:"ended_at"`
	Words    string             `json:"words,omitempty"`
	EventID  string             `json:"event_id,omitempty"`
	Sent     *sentWire          `json:"sent,omitempty"`
}

var sendRefusals = []string{
	SendUnclaimed, SendHolderLapsed, SendSessionStopped, SendNotInProject, SendForbiddenMode, SendNoSourceSession, SendTooLarge,
}

func (o Outcome) check() error {
	a := o.Answer
	refused := a.Result == SendRefused
	switch {
	case !refused && a.Result != SendDelivered && a.Result != SendStored:
		return fmt.Errorf("%q is no answer to record", a.Result)
	case refused && !slices.Contains(sendRefusals, a.Reason), !refused && a.Reason != "":
		return fmt.Errorf("%q is no reason for %s", a.Reason, a.Result)
	case refused && a.EventID != "":
		return fmt.Errorf("a message that was %s has the event id %q", a.Result, a.EventID)
	case refused && o.Sent != nil:
		return fmt.Errorf("a message that was %s has an end to tell of", a.Result)
	case o.Mailbox == "":
		return errors.New("it names no mailbox")
	case o.Ended != "" && (refused || o.Ended != EndExpired && o.Ended != EndRefused && o.Ended != EndConfirmed):
		return fmt.Errorf("a message that was %s ended as %q", a.Result, o.Ended)
	case (o.Ended == "") != (o.Sequence == 0), (o.Ended == "") != o.EndedAt.IsZero():
		return fmt.Errorf("an end %q names copy %d at %v: an end names both, and no other outcome names either", o.Ended, o.Sequence, o.EndedAt)
	}
	if err := checkTimes(o.EndedAt); err != nil {
		return err
	}
	if digest, err := hex.DecodeString(o.Words); o.Words != "" && (err != nil || len(digest) != sha256.Size) {
		return fmt.Errorf("%q is no digest of words", o.Words)
	}
	if o.Sent != nil {
		if err := o.Sent.check(); err != nil {
			return err
		}
	}
	if h := a.Holder; h != nil {
		if h.State != native.HolderLive && h.State != native.HolderUnresponsive && h.State != native.HolderGone || h.Epoch == 0 || h.Epoch > maxEpoch {
			return fmt.Errorf("its holder is %q with epoch %d", h.State, h.Epoch)
		}
		_, err := native.PresenceKey(h.Session, h.Process)
		return err
	}
	return nil
}

// EncodeOutcome is the stored text of o.
func EncodeOutcome(o Outcome) ([]byte, error) {
	wire := outcomeWire{
		V: recordVersion, Result: o.Answer.Result, Reason: orNull(o.Answer.Reason), Mailbox: o.Mailbox, Ended: orNull(o.Ended),
		Sequence: orNull(o.Sequence), EndedAt: millis(o.EndedAt), Words: o.Words, EventID: o.Answer.EventID,
	}
	if h := o.Answer.Holder; h != nil {
		wire.Holder = new(outcomeHolderWire(*h))
	}
	if s := o.Sent; s != nil {
		wire.Sent = &sentWire{
			DedupeKey: s.DedupeKey, SourceEventID: s.SourceEventID,
			Kind: s.From.Kind, Principal: orNull(s.From.Principal), Session: orNull(s.From.Session),
			NoticeTo: orNull(s.NoticeTo), NoticeID: s.NoticeID, NoticeEventID: s.NoticeEventID,
		}
	}
	return encodeRecord("an outcome", o.check(), wire)
}

// DecodeOutcome reads an outcome. An error is never "no outcome".
func DecodeOutcome(raw []byte) (Outcome, error) {
	return decodeRecord("an outcome", raw, func(wire outcomeWire) Outcome {
		o := Outcome{
			Answer:  SendAnswer{Result: wire.Result, Reason: orZero(wire.Reason), EventID: wire.EventID},
			Mailbox: wire.Mailbox, Ended: orZero(wire.Ended), Sequence: orZero(wire.Sequence), EndedAt: instant(wire.EndedAt), Words: wire.Words,
		}
		if wire.Holder != nil {
			o.Answer.Holder = new(AnswerHolder(*wire.Holder))
		}
		if s := wire.Sent; s != nil {
			o.Sent = &Sent{
				DedupeKey: s.DedupeKey, SourceEventID: s.SourceEventID,
				From:     Sender{Kind: s.Kind, Principal: orZero(s.Principal), Session: orZero(s.Session)},
				NoticeTo: orZero(s.NoticeTo), NoticeID: s.NoticeID, NoticeEventID: s.NoticeEventID,
			}
		}
		return o
	}, EncodeOutcome)
}
