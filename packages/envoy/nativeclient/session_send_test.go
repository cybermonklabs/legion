package nativeclient_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/publish"
)

// A session's own sends on the session rig: the test plays the catch-up service's reserve and
// settle endpoints, answering each request the session makes through its link's request mux, and
// the stream, whose answer to each store the rig's storeAnswer gives.

// sendSubject is the session's own agent subject, where its sends go.
var sendSubject = contracts.AgentSubject("INFRA", session)

// sendEnvelope is the nth send's envelope on sendSubject, from source, with a payload.
func sendEnvelope(source string, n int) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID:        fmt.Sprintf("send-event-%d", n),
		Source:         source,
		SourceEventID:  fmt.Sprintf("send-source-%d", n),
		Topic:          sendSubject,
		DedupeKey:      fmt.Sprintf("send-dedupe-%d", n),
		IssuedAt:       t0.Unix(),
		PayloadSummary: fmt.Sprintf("send %d", n),
		Payload:        fmt.Sprintf("the text of send %d", n),
		TraceID:        "trace",
		Sender:         &listenerwire.EnvelopeSender{SessionID: session},
	}
}

// sendResult is what one Send returned.
type sendResult struct {
	sent nativeclient.Sent
	err  error
}

// sendAsync runs a Send of env on s under id on a goroutine of its own, and returns where its
// result comes.
func sendAsync(t *testing.T, s *nativeclient.Session, id native.PublicationID, env listenerwire.Envelope) <-chan sendResult {
	results := make(chan sendResult, 1)
	go func() {
		sent, err := s.Send(testwait.Context(t), env.Topic, id, env)
		results <- sendResult{sent, err}
	}()
	return results
}

// newSendID draws a publication id of s's.
func newSendID(t *testing.T, s *nativeclient.Session) native.PublicationID {
	t.Helper()
	id, err := s.NewPublicationID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// sendCall waits for the nth (from 1) request the session made on verb's subject of its context.
func (r *sessionRig) sendCall(verb listenerwire.CatchupVerb, nth int) *serviceCall {
	r.t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), session, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return awaitRecorded(r.t, fmt.Sprintf("%s request %d", verb, nth), r.requests, func(all []*serviceCall) (*serviceCall, bool) {
		n := 0
		for _, c := range all {
			if c.subject == subject {
				if n++; n == nth {
					return c, true
				}
			}
		}
		return nil, false
	})
}

// callsOn is how many requests the session made on verb's subject so far.
func (r *sessionRig) callsOn(verb listenerwire.CatchupVerb) int {
	subject, err := native.SessionServiceSubject(string(verb), session, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, c := range r.requests.all() {
		if c.subject == subject {
			n++
		}
	}
	return n
}

// decodeCall is call's body as T.
func decodeCall[T listenerwire.CatchupWireType](t *testing.T, call *serviceCall) T {
	t.Helper()
	body, err := listenerwire.DecodeCatchup[T](call.data)
	if err != nil {
		t.Fatalf("the request on %s does not decode: %v", call.subject, err)
	}
	return body
}

// answerCall answers call with answer.
func answerCall[T listenerwire.CatchupWireType](t *testing.T, call *serviceCall, answer T) {
	t.Helper()
	data, err := listenerwire.EncodeCatchup(answer)
	if err != nil {
		t.Fatal(err)
	}
	call.answer <- data
}

// reserved answers reserve request call with counted, under a fresh instance where counted, and
// returns that instance, which the reservation's settle names.
func reserved(t *testing.T, call *serviceCall, counted bool) string {
	t.Helper()
	req := decodeCall[listenerwire.CatchupReserveRequest](t, call)
	var instance string
	if counted {
		instance = id.New()
	}
	answerCall(t, call, listenerwire.CatchupReserveAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupReserveResult{Counted: counted, Instance: instance}})
	return instance
}

// settled answers settle request call with refunded, and returns the request.
func settled(t *testing.T, call *serviceCall, refunded bool) listenerwire.CatchupSettleRequest {
	t.Helper()
	req := decodeCall[listenerwire.CatchupSettleRequest](t, call)
	answerCall(t, call, listenerwire.CatchupSettleAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupSettleResult{Refunded: refunded}})
	return req
}

// refusedAs requires err to be a *publish.Refused of reason.
func refusedAs(t *testing.T, err error, reason publish.Reason) {
	t.Helper()
	var refused *publish.Refused
	if !errors.As(err, &refused) || refused.Reason != reason {
		t.Fatalf("the send answered %v, want a refusal of reason %s", err, reason)
	}
}

// Each publication id is 16 bytes of the session's random source as 32 lowercase hexadecimal
// characters, a message id, drawn once for each call; a source that fails draws none, and the
// default source draws a fresh id each time. Catches: an id of fewer bits or another form, which a
// reservation refuses and a session could predict, or one drawn from anything but the injected
// source.
func TestNewPublicationIDIs128BitsOfTheSessionsRandomSource(t *testing.T) {
	t.Parallel()
	source := make([]byte, 32)
	for i := range source {
		source[i] = byte(i)
	}
	// An existing registration leaves the injected source's two draws to publication ids.
	r := startSessionRig(t, positionAt(contextID(t, "scope-o"), 2, 2), func(cfg *nativeclient.SessionConfig) { cfg.Random = bytes.NewReader(source) })
	for _, want := range []string{"000102030405060708090a0b0c0d0e0f", "101112131415161718191a1b1c1d1e1f"} {
		if got := newSendID(t, r.s); got != native.MsgIDPublicationID(want) {
			t.Fatalf("the session drew %+v, want the message id %s", got, want)
		}
	}
	if id, err := r.s.NewPublicationID(); err == nil {
		t.Fatalf("a spent source drew %+v", id)
	}

	fresh := startSessionRig(t, nil, nil)
	a, b := newSendID(t, fresh.s), newSendID(t, fresh.s)
	if a == b || len(a.Text) != 32 || strings.ToLower(a.Text) != a.Text || a.Kind != native.PublicationIDKindMsgID {
		t.Fatalf("crypto/rand drew %+v and %+v, want two distinct message ids of 32 lowercase hexadecimal characters", a, b)
	}
}

// A send that cannot carry a message, or names no id NewPublicationID draws, is refused before
// anything goes out, with no reservation and no store: an id of another kind, case or length, an
// envelope that does not validate or names another topic, one with no text to read, a blank
// payload_summary and no payload, which fails the envelope's validation, and a body past the
// source limit, which is SourceLimit where set and the connection's max payload where not. A send
// whose body is a payload_ref alone carries one, and goes; so does a one-line send, whose text is
// its payload_summary with no payload and no payload_ref, stored as its envelope's JSON. Catches:
// a send that stores a message with no text, one that refuses a one-line message as empty, one
// that publishes a body the stream refuses as too large, and one that reserves budget for a send
// it then refuses.
func TestASendThatCannotCarryABodyIsRefusedBeforeAnythingGoesOut(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) { cfg.SourceLimit = 1024 })
	good := newSendID(t, r.s)
	invalid := sendEnvelope("human", 1)
	invalid.TraceID = ""
	elsewhere := sendEnvelope("human", 1)
	elsewhere.Topic = contracts.AgentSubject("INFRA", "s2")
	blank := sendEnvelope("agent", 1)
	blank.PayloadSummary, blank.Payload = " \n", ""
	large := sendEnvelope("agent", 1)
	large.Payload = strings.Repeat("x", 1024)
	for _, c := range []struct {
		name   string
		id     native.PublicationID
		env    listenerwire.Envelope
		reason publish.Reason
	}{
		{"a position id", native.PositionPublicationID("stream", 1), sendEnvelope("agent", 1), publish.ReasonPublicationID},
		{"an upper-case id", native.MsgIDPublicationID(strings.ToUpper(good.Text)), sendEnvelope("agent", 1), publish.ReasonPublicationID},
		{"a short id", native.MsgIDPublicationID(good.Text[:31]), sendEnvelope("agent", 1), publish.ReasonPublicationID},
		{"an invalid envelope", good, invalid, publish.ReasonEnvelope},
		{"another topic", good, elsewhere, publish.ReasonEnvelope},
		{"a blank payload_summary and no payload", good, blank, publish.ReasonEnvelope},
		{"past the source limit", good, large, publish.ReasonTooLarge},
	} {
		_, err := r.s.Send(testwait.Context(t), sendSubject, c.id, c.env)
		if err == nil {
			t.Fatalf("%s: the send went", c.name)
		}
		refusedAs(t, err, c.reason)
	}
	if n, m := len(r.requests.all()), len(r.stores.all()); n != 0 || m != 0 {
		t.Fatalf("the refused sends made %d requests and %d stores", n, m)
	}

	payloadLimit := startSessionRig(t, nil, nil)
	big := sendEnvelope("human", 1)
	big.Payload = strings.Repeat("x", rigMaxPayload)
	_, err := payloadLimit.s.Send(testwait.Context(t), sendSubject, newSendID(t, payloadLimit.s), big)
	refusedAs(t, err, publish.ReasonTooLarge)
	if n := len(payloadLimit.stores.all()); n != 0 {
		t.Fatalf("a body past the connection's max payload was stored %d times", n)
	}
	ref := sendEnvelope("human", 2)
	ref.Payload, ref.PayloadRef = "", "dispatch://INFRA/artifact/text"
	if _, err := payloadLimit.s.Send(testwait.Context(t), sendSubject, newSendID(t, payloadLimit.s), ref); err != nil {
		t.Fatalf("a send whose body is a payload_ref: %v", err)
	}
	oneLine := sendEnvelope("human", 3)
	oneLine.Payload = ""
	if _, err := payloadLimit.s.Send(testwait.Context(t), sendSubject, newSendID(t, payloadLimit.s), oneLine); err != nil {
		t.Fatalf("a one-line send, its text its payload_summary alone: %v", err)
	}
	stores := payloadLimit.stores.all()
	body, err := publish.EnvelopeBody(sendSubject, oneLine)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(stores); n != 2 {
		t.Fatalf("the rig stored %d sends, want the payload_ref send and then the one-line send", n)
	}
	if !bytes.Equal(stores[1].body, body) {
		t.Fatalf("the rig stored the one-line send as %q, want its envelope %q", stores[1].body, body)
	}
}

// An agent's send is reserved first, under its publication id and source, with no store while the
// reservation waits; then stored under the same id as its Nats-Msg-Id, its body the envelope's
// JSON; then settled by the store's answer under the same id and the instance the reservation
// answered, each request under a request id of its own. A send of another source reserves and
// settles nothing, and an uncounted reservation is not settled. Catches: a publish before or
// without its reservation, a store under another id than the reservation's, a settle that names
// another publication or not the reservation's instance, which settles no charge this send took,
// and a request id reused across requests.
func TestAnAgentSendIsReservedThenStoredThenSettledUnderOneID(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	id := newSendID(t, r.s)
	env := sendEnvelope("agent", 1)
	results := sendAsync(t, r.s, id, env)
	call := r.sendCall(listenerwire.CatchupVerbReserve, 1)
	reserve := decodeCall[listenerwire.CatchupReserveRequest](t, call)
	if reserve.PublicationID != id.Text || reserve.Source != "agent" || len(reserve.RequestID) != 32 {
		t.Fatalf("the reservation asked %+v, want publication %s, source agent and a request id of 128 bits", reserve, id.Text)
	}
	_, stored := r.stores.read()
	testwait.Quiet(t, "a store before the reservation's answer", stored, 50*time.Millisecond,
		"the send waits on its reservation's reply and shows no state of its own until it comes")
	instance := reserved(t, call, true)
	store := awaitRecorded(t, "the store", r.stores, func(all []storeCall) (storeCall, bool) {
		if len(all) == 0 {
			return storeCall{}, false
		}
		return all[0], true
	})
	body, err := publish.EnvelopeBody(sendSubject, env)
	if err != nil {
		t.Fatal(err)
	}
	if store.subject != sendSubject || store.msgID != id.Text || !bytes.Equal(store.body, body) {
		t.Fatalf("the send stored %s under %q, want %s under %q with the envelope's JSON", store.subject, store.msgID, sendSubject, id.Text)
	}
	settle := settled(t, r.sendCall(listenerwire.CatchupVerbSettle, 1), false)
	if settle.PublicationID != id.Text || settle.Instance != instance || settle.Outcome != listenerwire.CatchupSettleStored || settle.RequestID == reserve.RequestID {
		t.Fatalf("the settle asked %+v after reservation %s answered instance %s, want the publication's stored outcome under that instance and a request id of its own", settle, reserve.RequestID, instance)
	}
	result := testwait.Receive(t, "the send", results)
	if result.err != nil || result.sent != (nativeclient.Sent{Stored: publish.Stored{Result: publish.ResultStored, Sequence: 1}, Counted: true, Settled: true}) {
		t.Fatalf("the send answered %+v, %v", result.sent, result.err)
	}

	human := testwait.Receive(t, "a human send", sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("human", 2)))
	if human.err != nil || human.sent.Counted || human.sent.Result != publish.ResultStored {
		t.Fatalf("a send whose source is not agent answered %+v, %v", human.sent, human.err)
	}
	uncounted := sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 3))
	reserved(t, r.sendCall(listenerwire.CatchupVerbReserve, 2), false)
	if got := testwait.Receive(t, "an uncounted send", uncounted); got.err != nil || got.sent.Counted || got.sent.Settled {
		t.Fatalf("an uncounted send answered %+v, %v", got.sent, got.err)
	}
	if n, m := r.callsOn(listenerwire.CatchupVerbReserve), r.callsOn(listenerwire.CatchupVerbSettle); n != 2 || m != 1 {
		t.Fatalf("the sends made %d reservations and %d settles, want 2 and 1", n, m)
	}
	if n := len(r.stores.all()); n != 3 {
		t.Fatalf("the sends stored %d messages, want 3", n)
	}
}

// A reservation that gets no answer within StoreAnswer, on the session's clock, an unavailable
// answer, the sender's empty budget and an answer naming another request each publish nothing,
// settle nothing and answer *Unavailable: after the service's one second where the session got no
// answer it takes, and after the wait an unavailable answer names. The empty budget's answer,
// unavailable with the reason sender_rate_limited, gives the caller that reason beside its wait.
// A refusal of any other code is the caller's exactly as the service answered it. Catches: a send
// that publishes when its reservation is unanswered or its sender's budget is empty, one that
// waits on the wall clock, one that takes an answer of another request, one that reports the
// empty budget as a refusal or drops its reason or its wait, and one that turns another refusal
// into a retry.
func TestAReservationWithNoAnswerOrARefusalPublishesNothing(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	unavailable := func(results <-chan sendResult, want time.Duration, reason listenerwire.CatchupRefusalReason) {
		t.Helper()
		got := testwait.Receive(t, "the send", results)
		var u *nativeclient.Unavailable
		if !errors.As(got.err, &u) || u.RetryAfter != want || u.Reason != reason {
			t.Fatalf("the send answered %+v, %v, want *Unavailable after %s with reason %q", got.sent, got.err, want, reason)
		}
	}

	results := sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 1))
	r.sendCall(listenerwire.CatchupVerbReserve, 1)
	r.clock.Advance(nativeclient.DefaultStoreAnswer)
	unavailable(results, time.Second, "")

	retry := uint64(2500)
	results = sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 2))
	call := r.sendCall(listenerwire.CatchupVerbReserve, 2)
	answerCall(t, call, listenerwire.CatchupReserveAnswer{RequestID: decodeCall[listenerwire.CatchupReserveRequest](t, call).RequestID,
		Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}})
	unavailable(results, 2500*time.Millisecond, "")

	results = sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 4))
	answerCall(t, r.sendCall(listenerwire.CatchupVerbReserve, 3), listenerwire.CatchupReserveAnswer{RequestID: id.New(), Result: &listenerwire.CatchupReserveResult{Counted: true, Instance: id.New()}})
	unavailable(results, time.Second, "")
	if c := r.countOf(nativeclient.CountReplyRefused, 1); !strings.HasPrefix(c.Detail, "reserve:") {
		t.Fatalf("the answer of another request was counted as %+v", c)
	}

	limited := uint64(1234)
	results = sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 5))
	call = r.sendCall(listenerwire.CatchupVerbReserve, 4)
	answerCall(t, call, listenerwire.CatchupReserveAnswer{RequestID: decodeCall[listenerwire.CatchupReserveRequest](t, call).RequestID,
		Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &limited, Reason: listenerwire.CatchupReasonSenderRateLimited}})
	unavailable(results, 1234*time.Millisecond, listenerwire.CatchupReasonSenderRateLimited)

	refusal := listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}
	results = sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 6))
	call = r.sendCall(listenerwire.CatchupVerbReserve, 5)
	answerCall(t, call, listenerwire.CatchupReserveAnswer{RequestID: decodeCall[listenerwire.CatchupReserveRequest](t, call).RequestID, Refusal: &refusal})
	got := testwait.Receive(t, "the refused send", results)
	var refused *nativeclient.ReservationRefused
	if !errors.As(got.err, &refused) || refused.Refusal != refusal {
		t.Fatalf("the refused send answered %v, want the service's refusal %+v unchanged", got.err, refusal)
	}
	if n := len(r.stores.all()); n != 0 {
		t.Fatalf("sends whose reservations were not granted stored %d messages", n)
	}
	if n := r.callsOn(listenerwire.CatchupVerbSettle); n != 0 {
		t.Fatalf("sends that reserved nothing made %d settles", n)
	}
}

// Each answer of the stream settles the outcome it means, and the send returns that answer
// unchanged: stored and duplicate as themselves, an uncaptured subject not_captured, every other
// refusal and every outage that stored nothing refused, and a lost acknowledgement or an earlier
// attempt still in process uncertain. A settle the service refuses is counted, and the send keeps
// its answer. Catches: a lost acknowledgement settled as a refusal, which refunds a message the
// stream may hold, an ungranted publish settled as uncertain, which charges a message nothing
// stored, and a send that hides the stream's answer behind its settle's.
func TestEachStoreAnswerSettlesTheOutcomeItMeans(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	cause := errors.New("the cause")
	for i, c := range []struct {
		stored publish.Stored
		err    error
		want   listenerwire.CatchupSettleOutcome
	}{
		{publish.Stored{Result: publish.ResultStored, Sequence: 4}, nil, listenerwire.CatchupSettleStored},
		{publish.Stored{Result: publish.ResultDuplicate, Sequence: 4}, nil, listenerwire.CatchupSettleDuplicate},
		{publish.Stored{}, &publish.Refused{Reason: publish.ReasonUncaptured, Err: cause}, listenerwire.CatchupSettleNotCaptured},
		{publish.Stored{}, &publish.Refused{Reason: publish.ReasonOutsideGrant, Err: cause}, listenerwire.CatchupSettleRefused},
		{publish.Stored{}, &publish.Refused{Reason: publish.ReasonTooLarge, Err: cause}, listenerwire.CatchupSettleRefused},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonUnavailable, Err: cause}, listenerwire.CatchupSettleRefused},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonStreamFull, Err: cause}, listenerwire.CatchupSettleRefused},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonNoLeader, Err: cause}, listenerwire.CatchupSettleRefused},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonUnconfirmed, Err: cause}, listenerwire.CatchupSettleRefused},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonStreamError, Err: cause}, listenerwire.CatchupSettleRefused},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonNoAcknowledgement, Err: cause}, listenerwire.CatchupSettleUncertain},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonInProcess, Err: cause}, listenerwire.CatchupSettleUncertain},
	} {
		r.mu.Lock()
		r.storeAnswer = func(storeCall) (publish.Stored, error) { return c.stored, c.err }
		r.mu.Unlock()
		results := sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", i))
		reserved(t, r.sendCall(listenerwire.CatchupVerbReserve, i+1), true)
		refunded := c.want != listenerwire.CatchupSettleStored && c.want != listenerwire.CatchupSettleUncertain
		if got := settled(t, r.sendCall(listenerwire.CatchupVerbSettle, i+1), refunded).Outcome; got != c.want {
			t.Fatalf("the store's answer %+v, %v settled %s, want %s", c.stored, c.err, got, c.want)
		}
		got := testwait.Receive(t, "the send", results)
		if got.err != c.err || got.sent != (nativeclient.Sent{Stored: c.stored, Counted: true, Settled: true, Refunded: refunded}) {
			t.Fatalf("the send answered %+v, %v, want %+v, %v", got.sent, got.err, c.stored, c.err)
		}
	}

	r.mu.Lock()
	r.storeAnswer = nil
	r.mu.Unlock()
	results := sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 99))
	reserved(t, r.sendCall(listenerwire.CatchupVerbReserve, 13), true)
	retry := uint64(1000)
	call := r.sendCall(listenerwire.CatchupVerbSettle, 13)
	answerCall(t, call, listenerwire.CatchupSettleAnswer{RequestID: decodeCall[listenerwire.CatchupSettleRequest](t, call).RequestID,
		Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}})
	got := testwait.Receive(t, "the send whose settle was refused", results)
	if got.err != nil || got.sent.Result != publish.ResultStored || !got.sent.Counted || got.sent.Settled {
		t.Fatalf("the send whose settle was refused answered %+v, %v", got.sent, got.err)
	}
	if c := r.countOf(nativeclient.CountSettleFailed, 1); !strings.Contains(c.Detail, "unavailable") {
		t.Fatalf("the refused settle was counted as %+v", c)
	}
}

// A send while the context has no connection publishes nothing and answers *Unavailable; once the
// session has closed, a send answers ErrClosed. Catches: a send that waits for a connection
// without end, or one that publishes on a connection the session gave up.
func TestASendWithNoConnectionPublishesNothing(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	r.link().drop()
	_, err := r.s.Send(testwait.Context(t), sendSubject, newSendID(t, r.s), sendEnvelope("agent", 1))
	var u *nativeclient.Unavailable
	if !errors.As(err, &u) || u.RetryAfter != time.Second {
		t.Fatalf("a send with no connection answered %v, want *Unavailable after a second", err)
	}
	if n, m := len(r.requests.all()), len(r.stores.all()); n != 0 || m != 0 {
		t.Fatalf("a send with no connection made %d requests and %d stores", n, m)
	}
	if err := r.s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Send(testwait.Context(t), sendSubject, native.MsgIDPublicationID(strings.Repeat("a", 32)), sendEnvelope("agent", 2)); !errors.Is(err, nativeclient.ErrClosed) {
		t.Fatalf("a send on a closed session answered %v, want ErrClosed", err)
	}
}
