//go:build natslive

package nativeclient_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/publish"
)

// chargeStandIn records the verb of every request the session makes of the catch-up service, in the
// order it took them, and answers each charge with the answer the test gave it last. A
// headResponder answers the session's other verbs.
type chargeStandIn struct {
	verbs *recorded[listenerwire.CatchupVerb]

	mu     sync.Mutex
	answer listenerwire.CatchupChargeAnswer
}

func startChargeStandIn(t *testing.T, r *liveRig) *chargeStandIn {
	t.Helper()
	c := &chargeStandIn{verbs: &recorded[listenerwire.CatchupVerb]{}}
	newHeadResponderWith(t, r, []string{liveSendSubject}, func(msg *nats.Msg) bool {
		verb := listenerwire.CatchupVerb(strings.Split(msg.Subject, ".")[3])
		c.verbs.add(verb)
		if verb != listenerwire.CatchupVerbCharge {
			return !slices.Contains(besideCharges, verb)
		}
		if req, ok := decoded[listenerwire.CatchupChargeRequest](t, msg); ok {
			c.mu.Lock()
			answer := c.answer
			c.mu.Unlock()
			answer.RequestID = req.RequestID
			respond(t, msg, answer)
		}
		return true
	})
	return c
}

// besideCharges is every verb a session that only sends asks beside its charges.
var besideCharges = []listenerwire.CatchupVerb{listenerwire.CatchupVerbTail, listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbCatchup, listenerwire.CatchupVerbRetire}

// charges is how many charges asked holds, failing t where it holds any other request than the
// verbs besideCharges.
func charges(t *testing.T, when string, asked []listenerwire.CatchupVerb) int {
	t.Helper()
	n := 0
	for _, verb := range asked {
		switch {
		case verb == listenerwire.CatchupVerbCharge:
			n++
		case !slices.Contains(besideCharges, verb):
			t.Fatalf("%s the session had asked %q, want charges, tail checks, registrations, reads and its retirement alone", when, asked)
		}
	}
	return n
}

// chargeRig is a live rig whose session's catch-up requests a chargeStandIn takes.
type chargeRig struct {
	*liveRig
	service *chargeStandIn
	tap     *wireTap
	s       *nativeclient.Session
}

func newChargeRig(t *testing.T) *chargeRig {
	t.Helper()
	r := &chargeRig{liveRig: newLiveRig(t, false), tap: newWireTap()}
	r.position()
	r.service = startChargeStandIn(t, r.liveRig)
	r.s = r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), r.tap.on)
	r.view(r.s, "the session's connect read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	return r
}

// send runs one send of the session whose charge the stand-in answers with answer, and requires
// that the session has taken charged charges in all once it returns, and the stream holds stored
// messages.
func (r *chargeRig) send(what string, id native.PublicationID, env listenerwire.Envelope, answer listenerwire.CatchupChargeAnswer, charged int, stored uint64) sendResult {
	t := r.t
	t.Helper()
	r.service.mu.Lock()
	r.service.answer = answer
	r.service.mu.Unlock()
	results := sendAsync(t, r.s, id, env)
	for {
		asked, more := r.service.verbs.read()
		if n := charges(t, "during "+what, asked); n > charged {
			t.Fatalf("during %s the session had taken %d charges, want %d", what, n, charged)
		}
		select {
		case got := <-results:
			if n := charges(t, "after "+what, r.service.verbs.all()); n != charged {
				t.Fatalf("after %s the session had taken %d charges, want %d", what, n, charged)
			}
			if n := r.sentOn(liveSendSubject); n != stored {
				t.Fatalf("after %s the stream holds %d messages on %s, want %d", what, n, liveSendSubject, stored)
			}
			return got
		case <-more:
		case <-testwait.Context(t).Done():
			t.Fatalf("%s never returned", what)
		}
	}
}

// countedCharge is a charge the sender's budget gave a message to.
var countedCharge = listenerwire.CatchupChargeAnswer{Result: &listenerwire.CatchupChargeResult{Counted: true}}

// go-v-send-dial, the first added case: a stand-in catch-up answers each charge and records every
// request of the session until it closes, over six sends one after another, and the record is read
// after each. An agent's send, the same send again under its publication id, which the stream
// answers as a duplicate, and an agent's send the stream refuses for its size each take one counted
// charge; an agent's send whose charge is not counted is stored; one whose charge is refused
// transfer_pending publishes nothing and gives its caller that refusal with its retry; and a send
// whose source is not agent takes no charge. The session asks nothing else but its tail checks,
// registrations, reads and retirement. Catches: a send again that reuses its first charge, a
// settle, a refund or any other request after a publish, an uncounted charge that stops its send, a
// publish after a refused charge, and a charge of a send that is not an agent's.
func TestGoVSendDialEachAgentSendTakesOneChargeAndAsksNothingAfterIt(t *testing.T) {
	t.Parallel()
	r := newChargeRig(t)
	// The session is given no SourceLimit, so only the stream refuses a message past this size.
	const streamLimit = 16 << 10
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.MaxMsgSize = streamLimit
	if _, err := r.operator.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatalf("bound %s's messages: %v", bus.Stream, err)
	}
	uncounted := listenerwire.CatchupChargeAnswer{Result: &listenerwire.CatchupChargeResult{}}
	retry := uint64(7000)
	refused := listenerwire.CatchupChargeAnswer{Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalTransferPending, RetryAfterMs: &retry}}

	id := newSendID(t, r.s)
	env := liveSendEnvelope(liveSendSubject, "agent", 1)
	first := r.send("an agent's send", id, env, countedCharge, 1, 1)
	if first.err != nil || first.sent.Result != publish.ResultStored || !first.sent.Counted {
		t.Fatalf("an agent's send answered %+v, %v, want stored and counted", first.sent, first.err)
	}
	again := r.send("the same send again", id, env, countedCharge, 2, 1)
	if again.err != nil || again.sent.Result != publish.ResultDuplicate || again.sent.Sequence != first.sent.Sequence || !again.sent.Counted {
		t.Fatalf("the same send again answered %+v, %v, want a counted duplicate of %d", again.sent, again.err, first.sent.Sequence)
	}
	large := liveSendEnvelope(liveSendSubject, "agent", 2)
	large.Payload = strings.Repeat("x", 2*streamLimit)
	past := r.send("a send past the stream's size", newSendID(t, r.s), large, countedCharge, 3, 1)
	refusedAs(t, past.err, publish.ReasonTooLarge)
	var answered *jetstream.APIError
	if !errors.As(past.err, &answered) || answered.ErrorCode != jetstream.JSErrCodeStreamMessageExceedsMaximum || !past.sent.Counted {
		t.Fatalf("a send past the stream's size answered %+v, %v, want the stream's own refusal, counted", past.sent, past.err)
	}
	free := r.send("a send the budget does not count", newSendID(t, r.s), liveSendEnvelope(liveSendSubject, "agent", 3), uncounted, 4, 2)
	if free.err != nil || free.sent.Result != publish.ResultStored || free.sent.Counted {
		t.Fatalf("a send the budget does not count answered %+v, %v, want stored and not counted", free.sent, free.err)
	}
	pending := r.send("a send whose charge is refused", newSendID(t, r.s), liveSendEnvelope(liveSendSubject, "agent", 4), refused, 5, 2)
	var refusal *nativeclient.ChargeRefused
	if !errors.As(pending.err, &refusal) || refusal.Refusal.Code != listenerwire.CatchupRefusalTransferPending ||
		refusal.Refusal.RetryAfterMs == nil || *refusal.Refusal.RetryAfterMs != retry {
		t.Fatalf("a send whose charge is refused answered %+v, %v, want transfer_pending with its retry of %d ms", pending.sent, pending.err, retry)
	}
	human := r.send("a human's send", newSendID(t, r.s), liveSendEnvelope(liveSendSubject, "human", 5), countedCharge, 5, 3)
	if human.err != nil || human.sent.Result != publish.ResultStored || human.sent.Counted {
		t.Fatalf("a human's send answered %+v, %v, want stored and not counted", human.sent, human.err)
	}

	endedWell(t, testwait.Receive(t, "the session's end", endOf(t, r.s)))
	// The closed session's wire holds everything it sent, and the stand-in takes the last of it on a
	// connection of its own.
	sent := 0
	for _, m := range messagesOf(r.tap.carried.all(), true) {
		if strings.HasPrefix(m.subject, native.CatchupPrefix) {
			sent++
		}
	}
	asked := awaitRecorded(t, "every request the session sent", r.service.verbs, func(all []listenerwire.CatchupVerb) ([]listenerwire.CatchupVerb, bool) {
		return all, len(all) >= sent
	})
	if n := charges(t, "once closed", asked); n != 5 || !slices.Contains(asked, listenerwire.CatchupVerbRetire) {
		t.Fatalf("once closed the session had asked %q, want five charges and its retirement", asked)
	}
}

// go-v-send-dial, the third added case: an agent's send past the server's max payload, which the
// library itself refuses, takes no charge and stores nothing. Catches: a library that charges
// before its own size refusal.
func TestGoVSendDialASendPastTheServersMaxPayloadTakesNoCharge(t *testing.T) {
	t.Parallel()
	r := newChargeRig(t)
	large := liveSendEnvelope(liveSendSubject, "agent", 1)
	large.Payload = strings.Repeat("x", int(r.operator.Conn().MaxPayload()))
	got := r.send("a send past the server's max payload", newSendID(t, r.s), large, countedCharge, 0, 0)
	refusedAs(t, got.err, publish.ReasonTooLarge)
	if got.sent.Counted {
		t.Fatalf("a send past the server's max payload answered %+v, want it not counted", got.sent)
	}
}

// go-v-send-dial, the fourth added case: a charge answered unavailable with no reason and a retry
// of 3 s ends the send with nothing published and the retryable outcome *Unavailable, with no
// reason and that 3 s. The same send again under its publication id is then charged and stored
// under that id. Catches: a library that gives its own one-second retry in place of catch-up's.
func TestGoVSendDialAnUnavailableChargeEndsTheSendWithTheWaitItNames(t *testing.T) {
	t.Parallel()
	r := newChargeRig(t)
	retry := uint64(3000)
	id := newSendID(t, r.s)
	env := liveSendEnvelope(liveSendSubject, "agent", 1)
	got := r.send("a send whose charge is unavailable", id, env,
		listenerwire.CatchupChargeAnswer{Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}}, 1, 0)
	var u *nativeclient.Unavailable
	if !errors.As(got.err, &u) || u.RetryAfter != 3*time.Second || u.Reason != "" {
		t.Fatalf("a send whose charge is unavailable answered %v, want *Unavailable after 3 s with no reason", got)
	}
	again := r.send("the same send again", id, env, countedCharge, 2, 1)
	if again.err != nil || again.sent.Result != publish.ResultStored {
		t.Fatalf("the same send again answered %v, want stored", again)
	}
	stored, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), bus.Stream, again.sent.Sequence)
	if err != nil {
		t.Fatalf("read the same send again: %v", err)
	}
	if held := nats.Header(stored.Header).Get(jetstream.MsgIDHeader); held != id.Text {
		t.Fatalf("the stream holds the same send again under id %q, want %q", held, id.Text)
	}
}
