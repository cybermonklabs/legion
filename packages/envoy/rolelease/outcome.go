package rolelease

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome is what became of a send. Its key is the copy's id, which holds the caller, the message id and the
// role. So the end of a copy finds its outcome by the copy alone. Mailbox is the identity of the mailbox
// stream that the answer was given for: after a loss or a restore the answer counts for nothing. Words is WordsOf
// the message. Without it nobody knows its words: an earlier release wrote the outcome, or the text was unreadable.
// An outcome of an earlier release also has no event id in its answer.
type Outcome struct {
	Answer  SendAnswer
	Mailbox string
	Ended   string
	Words   string
}

// WordsOf is the digest of what makes two messages under one id the same one, as a listener compares them: the
// role, the summary and the payload. Event ids and times differ at each try.
func WordsOf(to Role, summary, payload string) string {
	return digestOf(sha256.New(), "envoy-role-words-v1", to.Mailbox(), summary, payload)
}

func (o Outcome) repeat() SendAnswer {
	if o.Ended != "" {
		return SendAnswer{Result: SendEnded, Reason: o.Ended}
	}
	return o.Answer
}

// EndOutcome is the outcome of a message with these words that has ended. A copy without an outcome, or with a
// refusal, is one whose answer was lost: the copy itself shows that it was stored.
func EndOutcome(prev *Outcome, words, mailbox, reason string) Outcome {
	o := Outcome{Answer: SendAnswer{Result: SendStored}, Mailbox: mailbox, Ended: reason, Words: words}
	if prev != nil && prev.Mailbox == mailbox && prev.Answer.Result != SendRefused {
		o.Answer = prev.Answer
	}
	return o
}

type outcomeHolderWire struct {
	Session string             `json:"session"`
	Process string             `json:"process"`
	State   native.HolderState `json:"state"`
	Epoch   uint64             `json:"epoch"`
}

type outcomeWire struct {
	V       int                `json:"v"`
	Result  string             `json:"result"`
	Reason  *string            `json:"reason"`
	Holder  *outcomeHolderWire `json:"holder"`
	Mailbox string             `json:"mailbox"`
	Ended   *string            `json:"ended"`
	Words   string             `json:"words,omitempty"`
	EventID string             `json:"event_id,omitempty"`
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
	case o.Mailbox == "":
		return errors.New("it names no mailbox")
	case o.Ended != "" && (refused || o.Ended != EndExpired && o.Ended != EndRefused):
		return fmt.Errorf("a message that was %s ended as %q", a.Result, o.Ended)
	}
	if digest, err := hex.DecodeString(o.Words); o.Words != "" && (err != nil || len(digest) != sha256.Size) {
		return fmt.Errorf("%q is no digest of words", o.Words)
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
	wire := outcomeWire{V: recordVersion, Result: o.Answer.Result, Reason: orNull(o.Answer.Reason), Mailbox: o.Mailbox, Ended: orNull(o.Ended), Words: o.Words, EventID: o.Answer.EventID}
	if h := o.Answer.Holder; h != nil {
		wire.Holder = new(outcomeHolderWire(*h))
	}
	return encodeRecord("an outcome", o.check(), wire)
}

// DecodeOutcome reads an outcome. An error is never "no outcome".
func DecodeOutcome(raw []byte) (Outcome, error) {
	return decodeRecord("an outcome", raw, func(wire outcomeWire) Outcome {
		o := Outcome{Answer: SendAnswer{Result: wire.Result, Reason: orZero(wire.Reason), EventID: wire.EventID}, Mailbox: wire.Mailbox, Ended: orZero(wire.Ended), Words: wire.Words}
		if wire.Holder != nil {
			o.Answer.Holder = new(AnswerHolder(*wire.Holder))
		}
		return o
	}, EncodeOutcome)
}
