package rolelease

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome is what became of a send. Its key is the copy's id, which holds the caller, the message id
// and the role. So the end of a copy finds its outcome by the copy alone.
type Outcome struct {
	Answer SendAnswer
	// Mailbox is the identity of the mailbox stream that the answer was given for. After a loss or a
	// restore the answer counts for nothing.
	Mailbox string
	// Ended is EndExpired or EndRefused once the message has ended without a receipt.
	Ended string
}

func (o Outcome) repeat() SendAnswer {
	if o.Ended != "" {
		return SendAnswer{Result: SendEnded, Reason: o.Ended}
	}
	return o.Answer
}

// EndOutcome is the outcome of a message that has ended. A copy without an outcome, or with a refusal,
// is one whose answer was lost: the copy itself shows that it was stored.
func EndOutcome(prev *Outcome, mailbox string, e End) Outcome {
	o := Outcome{Answer: SendAnswer{Result: SendStored}, Mailbox: mailbox, Ended: e.Reason}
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
}

var sendRefusals = []string{
	SendUnclaimed, SendHolderLapsed, SendSessionStopped, SendForbiddenCaller, SendForbiddenMode, SendNoSourceSession, SendTooLarge,
}

func (o Outcome) check() error {
	a := o.Answer
	refused := a.Result == SendRefused
	switch {
	case !refused && a.Result != SendDelivered && a.Result != SendStored:
		return fmt.Errorf("%q is no answer to record", a.Result)
	case refused && !slices.Contains(sendRefusals, a.Reason), !refused && a.Reason != "":
		return fmt.Errorf("%q is no reason for %s", a.Reason, a.Result)
	case o.Mailbox == "":
		return errors.New("it names no mailbox")
	case o.Ended != "" && (refused || o.Ended != EndExpired && o.Ended != EndRefused):
		return fmt.Errorf("a message that was %s ended as %q", a.Result, o.Ended)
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
	wire := outcomeWire{V: recordVersion, Result: o.Answer.Result, Reason: orNull(o.Answer.Reason), Mailbox: o.Mailbox, Ended: orNull(o.Ended)}
	if h := o.Answer.Holder; h != nil {
		wire.Holder = new(outcomeHolderWire(*h))
	}
	return encodeRecord("an outcome", o.check(), wire)
}

// DecodeOutcome reads an outcome. An error is never "no outcome".
func DecodeOutcome(raw []byte) (Outcome, error) {
	return decodeRecord("an outcome", raw, func(wire outcomeWire) Outcome {
		o := Outcome{Answer: SendAnswer{Result: wire.Result, Reason: orZero(wire.Reason)}, Mailbox: wire.Mailbox, Ended: orZero(wire.Ended)}
		if wire.Holder != nil {
			o.Answer.Holder = new(AnswerHolder(*wire.Holder))
		}
		return o
	}, EncodeOutcome)
}
