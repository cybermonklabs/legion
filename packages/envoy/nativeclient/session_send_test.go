package nativeclient_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/publish"
)

// A session's own sends on the session rig: the test plays the catch-up service's charge endpoint,
// answering each request the session makes through its link's request mux, and the stream, whose
// answer to each store the rig's storeAnswer gives.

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

func (r sendResult) String() string { return fmt.Sprintf("%+v, %v", r.sent, r.err) }

// sendAsync runs a Send of env on s under id on a goroutine of its own, and returns where its
// result comes.
func sendAsync(t *testing.T, s *nativeclient.Session, id native.PublicationID, env listenerwire.Envelope) <-chan sendResult {
	return sendTo(t, s, env.Topic, id, env)
}

// sendTo is sendAsync of env to subject.
func sendTo(t *testing.T, s *nativeclient.Session, subject string, id native.PublicationID, env listenerwire.Envelope) <-chan sendResult {
	results := make(chan sendResult, 1)
	go func() {
		sent, err := s.Send(testwait.Context(t), subject, id, env)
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

// charged answers charge request call counted, or not, and returns the request.
func charged(t *testing.T, call *serviceCall, counted bool) listenerwire.CatchupChargeRequest {
	t.Helper()
	req := decodeCall[listenerwire.CatchupChargeRequest](t, call)
	answerCall(t, call, listenerwire.CatchupChargeAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupChargeResult{Counted: counted}})
	return req
}

// sent waits for the result of the send running on results, failing t at once where the session
// has asked the service more than asked times in all: a send's charge is its only request.
func (r *sessionRig) sent(what string, results <-chan sendResult, asked int) sendResult {
	r.t.Helper()
	for {
		requests, changed := r.requests.read()
		if len(requests) > asked {
			r.t.Fatalf("%s: the session asked on %s, its request %d, want %d in all", what, requests[asked].subject, asked+1, asked)
		}
		select {
		case got := <-results:
			return got
		case <-changed:
		case <-testwait.Context(r.t).Done():
			r.t.Fatalf("%s never returned", what)
		}
	}
}

// sendOfSize is env with a payload that makes its publish under id size bytes, as NATS counts them
// against a limit: the header block and the body.
func sendOfSize(t *testing.T, env listenerwire.Envelope, id native.PublicationID, size int) listenerwire.Envelope {
	t.Helper()
	header := "NATS/1.0\r\nNats-Msg-Id: " + id.Text + "\r\nNats-Expected-Stream: ENVOY_NOTIFICATIONS\r\n\r\n"
	env.Payload = "x"
	body, err := publish.EnvelopeBody(env.Topic, env)
	if err != nil {
		t.Fatal(err)
	}
	env.Payload = strings.Repeat("x", 1+size-len(header)-len(body))
	return env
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
// session could predict, or one drawn from anything but the injected source.
func TestNewPublicationIDIs128BitsOfTheSessionsRandomSource(t *testing.T) {
	t.Parallel()
	source := make([]byte, 32)
	for i := range source {
		source[i] = byte(i)
	}
	// An existing registration leaves the injected source's two draws to publication ids.
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) { cfg.Random = bytes.NewReader(source) })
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
// anything goes out, with no charge and no store: an id of another kind, case or length, a subject
// with a space, which nats.go refuses, an envelope that does not validate or names another topic,
// one with a time or a github_body that every reader of the message refuses, and one with no text to
// read, a blank payload_summary and no payload, which fails the envelope's validation. A send whose
// body is a payload_ref alone carries one, and goes; so do a send with that time and that body at the
// bound a reader takes, in a format this release does not read, and a one-line send, whose text is
// its payload_summary with no payload and no payload_ref, stored as its envelope's JSON. Catches: a
// send that stores a message with no text or one its readers refuse for good, one that refuses a
// one-line message as empty, and one that takes a charge for a send it then refuses.
func TestASendThatCannotCarryABodyIsRefusedBeforeAnythingGoesOut(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	good := newSendID(t, r.s)
	invalid := sendEnvelope("agent", 1)
	invalid.TraceID = ""
	elsewhere := sendEnvelope("agent", 1)
	elsewhere.Topic = contracts.AgentSubject("INFRA", "s2")
	blank := sendEnvelope("agent", 1)
	blank.PayloadSummary, blank.Payload = " \n", ""
	spaced := sendEnvelope("agent", 1)
	spaced.Topic += " x"
	latest := int64(1<<53 - 1)
	past := latest + 1
	late := sendEnvelope("agent", 1)
	late.ExpiresAt = &past
	short := sendEnvelope("agent", 1)
	short.GithubBody = "é"
	for _, c := range []struct {
		name    string
		subject string
		id      native.PublicationID
		env     listenerwire.Envelope
		reason  publish.Reason
	}{
		{"a position id", sendSubject, native.PositionPublicationID("stream", 1), sendEnvelope("agent", 1), publish.ReasonPublicationID},
		{"an upper-case id", sendSubject, native.MsgIDPublicationID(strings.ToUpper(good.Text)), sendEnvelope("agent", 1), publish.ReasonPublicationID},
		{"a short id", sendSubject, native.MsgIDPublicationID(good.Text[:31]), sendEnvelope("agent", 1), publish.ReasonPublicationID},
		{"a subject with a space", spaced.Topic, good, spaced, publish.ReasonSubject},
		{"an invalid envelope", sendSubject, good, invalid, publish.ReasonEnvelope},
		{"another topic", sendSubject, good, elsewhere, publish.ReasonEnvelope},
		{"a blank payload_summary and no payload", sendSubject, good, blank, publish.ReasonEnvelope},
		{"an expires_at past every reader's bound", sendSubject, good, late, publish.ReasonEnvelope},
		{"a github_body of one character", sendSubject, good, short, publish.ReasonEnvelope},
	} {
		got := r.sent(c.name, sendTo(t, r.s, c.subject, c.id, c.env), 0)
		if got.err == nil {
			t.Fatalf("%s: the send went", c.name)
		}
		refusedAs(t, got.err, c.reason)
	}
	for _, subject := range []string{
		"envoy.roles.v1.send.session." + session + ".architect",
		"envoy.roles.v1.",
		"envoy.catchup.v1.tail.session." + session + ".x",
		"$KV.envoy_session_positions.p.x",
		"$JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS",
		"notifications",
		"notifications.",
		"notifications.*",
		"notifications.>",
		"notificationsx.agent.INFRA.s2",
		"notifications..agent",
		"notifications.agent.\x00",
		"notifications.agent.\xff",
	} {
		env := sendEnvelope("agent", 1)
		env.Topic = subject
		got := r.sent(subject, sendTo(t, r.s, subject, good, env), 0)
		refusedAs(t, got.err, publish.ReasonSubject)
	}
	if n := len(r.stores.all()); n != 0 {
		t.Fatalf("the refused sends were stored %d times", n)
	}

	ref := sendEnvelope("human", 2)
	ref.Payload, ref.PayloadRef = "", "dispatch://INFRA/artifact/text"
	if _, err := r.s.Send(testwait.Context(t), sendSubject, newSendID(t, r.s), ref); err != nil {
		t.Fatalf("a send whose body is a payload_ref: %v", err)
	}
	bounded := sendEnvelope("human", 4)
	bounded.Format, bounded.ExpiresAt, bounded.GithubBody = 2, &latest, "éé"
	if _, err := r.s.Send(testwait.Context(t), sendSubject, newSendID(t, r.s), bounded); err != nil {
		t.Fatalf("a send of format 2 with its fields at the readers' bounds: %v", err)
	}
	oneLine := sendEnvelope("human", 3)
	oneLine.Payload = ""
	if _, err := r.s.Send(testwait.Context(t), sendSubject, newSendID(t, r.s), oneLine); err != nil {
		t.Fatalf("a one-line send, its text its payload_summary alone: %v", err)
	}
	stores := r.stores.all()
	body, err := publish.EnvelopeBody(sendSubject, oneLine)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(stores); n != 3 {
		t.Fatalf("the rig stored %d sends, want the payload_ref send, the bounded send and then the one-line send", n)
	}
	if !bytes.Equal(stores[2].body, body) {
		t.Fatalf("the rig stored the one-line send as %q, want its envelope %q", stores[2].body, body)
	}
}

func TestASendTakesASubjectOfTheNativeBound(t *testing.T) {
	t.Parallel()
	r := startPreparedSessionRig(t, nil, nil, func(r *sessionRig) { r.maxPayload = 4 * native.SubjectMaxBytes })
	for _, past := range []int{0, 1} {
		env := sendEnvelope([]string{"human", "agent"}[past], 1)
		env.Topic = "notifications." + strings.Repeat("a", native.SubjectMaxBytes-len("notifications.")+past)
		got := r.sent("a subject at or past the bound", sendTo(t, r.s, env.Topic, newSendID(t, r.s), env), 0)
		if past == 1 {
			refusedAs(t, got.err, publish.ReasonSubject)
		} else if got.err != nil {
			t.Fatalf("a send to a subject of %d bytes: %v", len(env.Topic), got.err)
		}
	}
	if stores := r.stores.all(); len(stores) != 1 || len(stores[0].subject) != native.SubjectMaxBytes {
		t.Fatalf("the rig stored %d sends, want the one of the longest subject", len(stores))
	}
}

// The limit of a send bounds what NATS counts, its publish's header block and body: SourceLimit
// where it is set, and never more than the connection's max payload. The largest send that fits
// takes one charge and is stored; one a byte larger is refused too_large with no charge and no
// store. Catches: a limit read against the body alone, whose send nats.go or the stream refuses
// after its charge, a limit that leaves out room a send may use, and a SourceLimit past the max
// payload taken as it stands.
func TestASendPastItsLimitTakesNoCharge(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		sourceLimit int64
		largest     int
	}{
		{"the source limit", 1024, 1024},
		{"the max payload where no source limit is set", 0, rigMaxPayload},
		{"the max payload below the source limit", 2 * rigMaxPayload, rigMaxPayload},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := startSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) { cfg.SourceLimit = c.sourceLimit })
			id := newSendID(t, r.s)
			past := r.sent("the send a byte past the limit", sendAsync(t, r.s, id, sendOfSize(t, sendEnvelope("agent", 1), id, c.largest+1)), 0)
			refusedAs(t, past.err, publish.ReasonTooLarge)
			if n := len(r.stores.all()); n != 0 {
				t.Fatalf("the send a byte past the limit was stored %d times", n)
			}
			fits := sendAsync(t, r.s, id, sendOfSize(t, sendEnvelope("agent", 1), id, c.largest))
			call := testwait.UntilBeforeAnswer(t, "the charge of the largest send that fits", "the send", fits, func() (*serviceCall, bool) {
				all := r.requests.all()
				if len(all) == 0 {
					return nil, false
				}
				return all[0], true
			})
			charged(t, call, true)
			if got := r.sent("the largest send that fits", fits, 1); got.err != nil || got.sent.Result != publish.ResultStored {
				t.Fatalf("the largest send that fits answered %+v, %v, want stored", got.sent, got.err)
			}
		})
	}
}

// An agent's send takes one charge first, naming its source, with no store while the charge waits;
// then it is stored under its publication id as its Nats-Msg-Id, its body the envelope's JSON. The
// same send again under the same id takes a charge of its own, under a request id of its own. A
// charge the service does not count lets its send go on, and a send of another source takes none.
// Catches: a publish before or without its charge, a store under another id than the caller's, a
// send again that reuses its first charge, an uncounted charge read as a refusal, and a charge of a
// send that is not an agent's.
func TestAnAgentSendTakesOneChargeAndIsThenStoredUnderItsID(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	id := newSendID(t, r.s)
	env := sendEnvelope("agent", 1)
	results := sendAsync(t, r.s, id, env)
	call := r.sendCall(listenerwire.CatchupVerbCharge, 1)
	_, stored := r.stores.read()
	testwait.Quiet(t, "a store before the charge's answer", stored, 50*time.Millisecond,
		"the send waits on its charge's reply and shows no state of its own until it comes")
	first := charged(t, call, true)
	if first.Source != "agent" || len(first.RequestID) != 32 {
		t.Fatalf("the charge asked %+v, want source agent and a request id of 128 bits", first)
	}
	if got := r.sent("the send", results, 1); got.err != nil || got.sent != (nativeclient.Sent{Stored: publish.Stored{Result: publish.ResultStored, Sequence: 1}, Counted: true}) {
		t.Fatalf("the send answered %+v, %v, want stored at 1 and counted", got.sent, got.err)
	}
	body, err := publish.EnvelopeBody(sendSubject, env)
	if err != nil {
		t.Fatal(err)
	}
	if store := r.stores.all()[0]; store.subject != sendSubject || store.msgID != id.Text || !bytes.Equal(store.body, body) {
		t.Fatalf("the send stored %s under %q, want %s under %q with the envelope's JSON", store.subject, store.msgID, sendSubject, id.Text)
	}

	results = sendAsync(t, r.s, id, env)
	again := testwait.UntilBeforeAnswer(t, "the charge of the send again", "the send again", results, func() (*serviceCall, bool) {
		all := r.requests.all()
		if len(all) < 2 {
			return nil, false
		}
		return all[1], true
	})
	if req := charged(t, again, true); req.RequestID == first.RequestID {
		t.Fatalf("the send again charged under request id %s, its first charge's", req.RequestID)
	}
	if got := r.sent("the send again", results, 2); got.err != nil || r.stores.all()[1].msgID != id.Text {
		t.Fatalf("the send again answered %v and stored under %q, want it under %q", got.err, r.stores.all()[1].msgID, id.Text)
	}

	results = sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", 2))
	charged(t, r.sendCall(listenerwire.CatchupVerbCharge, 3), false)
	if got := r.sent("an uncounted send", results, 3); got.err != nil || got.sent.Counted || got.sent.Result != publish.ResultStored {
		t.Fatalf("an uncounted send answered %+v, %v, want stored and not counted", got.sent, got.err)
	}
	human := r.sent("a human send", sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("human", 3)), 3)
	if human.err != nil || human.sent.Counted || human.sent.Result != publish.ResultStored {
		t.Fatalf("a send whose source is not agent answered %+v, %v, want stored and not counted", human.sent, human.err)
	}
}

// A charge that gets no answer within StoreAnswer, on the session's clock, an answer that names
// another request, the sender's empty budget and a refusal of another code each end the send with
// nothing published. The first two answer *Unavailable after one second, and the empty budget
// *Unavailable with its reason, sender_rate_limited, after the wait the service names; the refusal
// is the caller's as the service answered it, its retry included. Each attempt goes under one
// publication id, and once a charge is answered the send is stored under that id. Catches: a send
// that publishes when its charge is unanswered or refused, one that waits on the wall clock, one
// that takes an answer of another request, one that drops the empty budget's reason, and one that
// turns another refusal into a retry.
func TestAChargeWithNoAnswerOrARefusalPublishesNothing(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) { cfg.StoreAnswer = time.Hour })
	id, env := newSendID(t, r.s), sendEnvelope("agent", 1)
	n := 0
	attempt := func(what string, answer func(*serviceCall)) sendResult {
		t.Helper()
		n++
		results := sendAsync(t, r.s, id, env)
		answer(r.sendCall(listenerwire.CatchupVerbCharge, n))
		got := r.sent(what, results, n)
		if stores := len(r.stores.all()); stores != 0 {
			t.Fatalf("%s was stored", what)
		}
		return got
	}
	unavailable := func(what string, got sendResult, want time.Duration, reason listenerwire.CatchupRefusalReason) {
		t.Helper()
		var u *nativeclient.Unavailable
		if !errors.As(got.err, &u) || u.RetryAfter != want || u.Reason != reason {
			t.Fatalf("%s answered %+v, %v, want *Unavailable after %s with reason %q", what, got.sent, got.err, want, reason)
		}
	}
	refuse := func(refusal listenerwire.CatchupRefusal) func(*serviceCall) {
		return func(call *serviceCall) {
			answerCall(t, call, listenerwire.CatchupChargeAnswer{RequestID: decodeCall[listenerwire.CatchupChargeRequest](t, call).RequestID, Refusal: &refusal})
		}
	}

	unavailable("the send whose charge got no answer",
		attempt("the send whose charge got no answer", func(*serviceCall) { r.clock.Advance(time.Hour) }), time.Second, "")
	unavailable("the send whose charge got another request's answer",
		attempt("the send whose charge got another request's answer", func(call *serviceCall) {
			answerCall(t, call, listenerwire.CatchupChargeAnswer{RequestID: strings.Repeat("0", 32), Result: &listenerwire.CatchupChargeResult{Counted: true}})
		}), time.Second, "")
	if c := r.countOf(nativeclient.CountReplyRefused, 1); !strings.HasPrefix(c.Detail, "charge:") {
		t.Fatalf("the answer of another request was counted as %+v", c)
	}
	empty, transfer := uint64(1234), uint64(7000)
	unavailable("the send past the sender's budget",
		attempt("the send past the sender's budget", refuse(listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &empty, Reason: listenerwire.CatchupReasonSenderRateLimited})),
		1234*time.Millisecond, listenerwire.CatchupReasonSenderRateLimited)
	got := attempt("the refused send", refuse(listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalTransferPending, RetryAfterMs: &transfer}))
	var refused *nativeclient.ChargeRefused
	var retryable *nativeclient.Unavailable
	if errors.As(got.err, &retryable) || !errors.As(got.err, &refused) || refused.Refusal.Code != listenerwire.CatchupRefusalTransferPending || refused.Refusal.RetryAfterMs == nil || *refused.Refusal.RetryAfterMs != 7000 {
		t.Fatalf("the refused send answered %v, want the service's transfer_pending with its retry of 7000 ms, and no *Unavailable", got.err)
	}

	results := sendAsync(t, r.s, id, env)
	charged(t, r.sendCall(listenerwire.CatchupVerbCharge, n+1), true)
	if got := r.sent("the send once its charge is answered", results, n+1); got.err != nil {
		t.Fatalf("the send once its charge is answered: %v", got.err)
	}
	if stores := r.stores.all(); len(stores) != 1 || stores[0].msgID != id.Text {
		t.Fatalf("the rig stored %+v, want the send once under %q", stores, id.Text)
	}
}

// Whatever the stream answers a counted send, stored, a duplicate, a refusal, an outage or a
// failure package publish does not name, the send returns that answer, still counted, and the
// session asks the service nothing after the publish, up to its close. Catches: a send that gives
// its charge back or reports what became of its publish.
func TestASendAsksTheServiceNothingAfterItsPublish(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	cause := errors.New("the cause")
	answers := []struct {
		stored publish.Stored
		err    error
	}{
		{publish.Stored{Result: publish.ResultStored, Sequence: 4}, nil},
		{publish.Stored{Result: publish.ResultDuplicate, Sequence: 4}, nil},
		{publish.Stored{}, &publish.Refused{Reason: publish.ReasonUncaptured, Err: cause}},
		{publish.Stored{}, &publish.Refused{Reason: publish.ReasonOutsideGrant, Err: cause}},
		{publish.Stored{}, &publish.Refused{Reason: publish.ReasonTooLarge, Err: cause}},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonUnavailable, Err: cause}},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonStreamFull, Err: cause}},
		{publish.Stored{}, &publish.Outage{Reason: publish.ReasonNoAcknowledgement, Err: cause}},
		{publish.Stored{}, cause},
	}
	for i, c := range answers {
		r.mu.Lock()
		r.storeAnswer = func(storeCall) (publish.Stored, error) { return c.stored, c.err }
		r.mu.Unlock()
		results := sendAsync(t, r.s, newSendID(t, r.s), sendEnvelope("agent", i))
		charged(t, r.sendCall(listenerwire.CatchupVerbCharge, i+1), true)
		got := r.sent(fmt.Sprintf("the send the stream answered %+v, %v", c.stored, c.err), results, i+1)
		if got.err != c.err || got.sent != (nativeclient.Sent{Stored: c.stored, Counted: true}) {
			t.Fatalf("the send answered %+v, %v, want the stream's %+v, %v, counted", got.sent, got.err, c.stored, c.err)
		}
	}
	if err := r.s.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(r.requests.all()); n != len(answers) {
		t.Fatalf("the session asked the service %d times over %d sends, want one charge each", n, len(answers))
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
