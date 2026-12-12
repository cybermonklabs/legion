//go:build natslive

package nativeclient_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/publish"
	"github.com/sjawhar/envoy/topology"
)

// A session's own sends on real NATS: the live rig's cluster, whose session account reaches
// ENVOY_NOTIFICATIONS for the session's own agent subject alone, through an import of the store
// account's, as the session's rendered grant does, and the real catch-up service, which reserves
// and settles each counted send on its one budget record for the session. No stand-in answers any
// request here: every reservation, settle and acknowledgement is the real service's or the
// stream's.

// liveSendSubject is the session's own agent subject, the one subject its grant lets it send on.
var liveSendSubject = contracts.AgentSubject("INFRA", liveSession)

// sendRate is the catch-up service's sender budget: two messages a minute, two at once, so no
// message comes back within a test.
var sendRate = []string{bus.SenderMessagesPerMinuteEnvVar + "=2", bus.SenderMessageBurstEnvVar + "=2"}

// liveSendEnvelope is the nth send's envelope on subject, from source.
func liveSendEnvelope(subject, source string, n int) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID:        fmt.Sprintf("live-send-event-%d", n),
		Source:         source,
		SourceEventID:  fmt.Sprintf("live-send-source-%d", n),
		Topic:          subject,
		DedupeKey:      fmt.Sprintf("live-send-dedupe-%d", n),
		IssuedAt:       time.Now().Unix(),
		PayloadSummary: fmt.Sprintf("live send %d", n),
		Payload:        fmt.Sprintf("the text of live send %d", n),
		TraceID:        "trace",
		Sender:         &listenerwire.EnvelopeSender{SessionID: liveSession},
	}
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

// liveSendAsync runs a Send of env on s under id on a goroutine of its own, and returns where its
// result comes.
func liveSendAsync(t *testing.T, s *nativeclient.Session, id native.PublicationID, env listenerwire.Envelope) <-chan sendResult {
	results := make(chan sendResult, 1)
	go func() {
		sent, err := s.Send(testwait.Context(t), env.Topic, id, env)
		results <- sendResult{sent, err}
	}()
	return results
}

// budget is the session's sender budget record as the bucket holds it, the zero record where the
// key holds none.
func (r *liveRig) budget() listenerwire.CatchupBudgetRecord {
	r.t.Helper()
	kv, err := r.operator.KeyValue(testwait.Context(r.t), topology.SenderBudgetBucket)
	if err != nil {
		r.t.Fatalf("open the sender budget bucket: %v", err)
	}
	entry, err := kv.Get(testwait.Context(r.t), liveSession)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return listenerwire.CatchupBudgetRecord{}
	}
	if err != nil {
		r.t.Fatalf("read the session's sender budget: %v", err)
	}
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](entry.Value())
	if err != nil {
		r.t.Fatalf("the session's sender budget record: %v", err)
	}
	return record
}

// sentOn is how many messages ENVOY_NOTIFICATIONS holds on subject.
func (r *liveRig) sentOn(subject string) uint64 {
	r.t.Helper()
	stream, err := r.operator.Stream(testwait.Context(r.t), bus.Stream)
	if err != nil {
		r.t.Fatalf("open %s: %v", bus.Stream, err)
	}
	info, err := stream.Info(testwait.Context(r.t), jetstream.WithSubjectFilter(subject))
	if err != nil {
		r.t.Fatalf("read %s's subjects: %v", bus.Stream, err)
	}
	return info.State.Subjects[subject]
}

// nextSequence is the sequence ENVOY_NOTIFICATIONS gives the next message it stores.
func (r *liveRig) nextSequence() uint64 {
	r.t.Helper()
	stream, err := r.operator.Stream(testwait.Context(r.t), bus.Stream)
	if err != nil {
		r.t.Fatalf("open %s: %v", bus.Stream, err)
	}
	return stream.CachedInfo().State.LastSeq + 1
}

// libs-v-send-dial, stable publication ids through a lost acknowledgement: the stream stores an
// agent's send whose acknowledgement the proxy holds back; the send ends at its acknowledgement
// wait, on the session's clock, as an outage it settles uncertain, which keeps the charge. The
// caller's retry under the same publication id reserves again, is answered duplicate with the
// first copy's sequence, and settles duplicate, which gives the retry's charge back: the stream
// holds one copy, and the budget is charged once. Catches: a retry under a new id, which stores a
// second copy, a lost acknowledgement read as a refusal, which refunds a stored message, and a
// duplicate settled as stored, which charges one message twice.
func TestLibsVSendDialASendKeepsItsPublicationIDThroughALostAcknowledgement(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	next := r.nextSequence()
	held := proxy.WithholdPublishAck(bus.Stream, next)
	id := newSendID(t, s)
	env := liveSendEnvelope(liveSendSubject, "agent", 1)
	results := liveSendAsync(t, s, id, env)
	testwait.Receive(t, "the stored send's acknowledgement held back", held.Held())
	r.clock.Advance(nativeclient.DefaultStoreAnswer)
	first := testwait.Receive(t, "the send whose acknowledgement was lost", results)
	var outage *publish.Outage
	if !errors.As(first.err, &outage) || outage.Reason != publish.ReasonNoAcknowledgement {
		t.Fatalf("the send whose acknowledgement was lost answered %v, want an outage of no acknowledgement", first.err)
	}
	if !first.sent.Counted || !first.sent.Settled || first.sent.Refunded {
		t.Fatalf("the send whose acknowledgement was lost settled %+v, want a charge it keeps", first.sent)
	}
	held.Release()

	again, err := s.Send(testwait.Context(t), liveSendSubject, id, env)
	if err != nil || again.Result != publish.ResultDuplicate || again.Sequence != next {
		t.Fatalf("the retry answered %+v, %v, want a duplicate of the copy at %d", again, err, next)
	}
	if !again.Counted || !again.Settled || !again.Refunded {
		t.Fatalf("the retry settled %+v, want its charge given back", again)
	}
	if n := r.sentOn(liveSendSubject); n != 1 {
		t.Fatalf("the stream holds %d copies of the send, want 1", n)
	}
	if b := r.budget(); b.Balance != 1 || len(b.Reservations) != 0 {
		t.Fatalf("the budget holds %+v, want one message of two spent and no reservation open", b)
	}
}

// libs-v-send-dial, retryable unavailable without a publish: the proxy holds back the send's
// reservation, which so gets no answer within StoreAnswer on the session's clock, and the send
// answers *Unavailable after one second with nothing published. With the budget's stream gone,
// the real service answers the next reservation unavailable, and that send publishes nothing
// either. Catches: a send that publishes when its reservation is unanswered or unavailable, and
// one that waits on the wall clock for its answer.
func TestLibsVSendDialAnUnansweredOrUnavailableReservationPublishesNothing(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	held := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbReserve, r.ctx), "")
	s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	unavailable := func(results <-chan sendResult) {
		t.Helper()
		got := testwait.Receive(t, "the send", results)
		var u *nativeclient.Unavailable
		if !errors.As(got.err, &u) || u.RetryAfter != time.Second {
			t.Fatalf("the send answered %+v, %v, want *Unavailable after a second", got.sent, got.err)
		}
	}

	results := liveSendAsync(t, s, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 1))
	select {
	case <-held.Held():
	case got := <-results:
		t.Fatalf("the send answered %+v, %v with no reservation held back", got.sent, got.err)
	case <-testwait.Context(t).Done():
		t.Fatal("the send's reservation never reached the proxy")
	}
	r.clock.Advance(nativeclient.DefaultStoreAnswer)
	unavailable(results)
	if n := publishedOf(proxy.TakeSubjects(t), liveSendSubject); n != 0 {
		t.Fatalf("the send whose reservation got no answer published %d times", n)
	}
	held.Release()

	if err := r.operator.DeleteStream(testwait.Context(t), "KV_"+topology.SenderBudgetBucket); err != nil {
		t.Fatalf("delete the sender budget's stream: %v", err)
	}
	unavailable(liveSendAsync(t, s, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 2)))
	if n := publishedOf(proxy.TakeSubjects(t), liveSendSubject); n != 0 {
		t.Fatalf("the send whose reservation was answered unavailable published %d times", n)
	}
	if n := r.sentOn(liveSendSubject); n != 0 {
		t.Fatalf("the stream holds %d sends, want none", n)
	}
}

// libs-v-send-dial, a reserved send: an agent's send is reserved, stored under its publication
// id as its Nats-Msg-Id with the envelope's JSON as its body, and settled stored, which keeps the
// one message it charged and leaves no reservation open; a human's send reserves nothing and
// charges nothing. Catches: a store under another id than the reservation's, a settle that does
// not reach the service, which leaves the reservation open, and a send of another source that
// spends the agent's budget.
func TestLibsVSendDialAReservedSendIsStoredThenSettled(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	id := newSendID(t, s)
	env := liveSendEnvelope(liveSendSubject, "agent", 1)
	sent, err := s.Send(testwait.Context(t), liveSendSubject, id, env)
	if err != nil || sent.Result != publish.ResultStored || !sent.Counted || !sent.Settled || sent.Refunded {
		t.Fatalf("the send answered %+v, %v, want stored and settled with its charge kept", sent, err)
	}
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := stream.GetLastMsgForSubject(testwait.Context(t), liveSendSubject)
	if err != nil {
		t.Fatalf("read the send: %v", err)
	}
	body, err := publish.EnvelopeBody(liveSendSubject, env)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Sequence != sent.Sequence || msg.Header.Get(jetstream.MsgIDHeader) != id.Text || !bytes.Equal(msg.Data, body) {
		t.Fatalf("the stream holds %q at %d under id %q, want the envelope at %d under %q", msg.Data, msg.Sequence, msg.Header.Get(jetstream.MsgIDHeader), sent.Sequence, id.Text)
	}
	if b := r.budget(); b.Balance != 1 || len(b.Reservations) != 0 {
		t.Fatalf("the budget holds %+v, want one message of two spent and no reservation open", b)
	}

	human, err := s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), liveSendEnvelope(liveSendSubject, "human", 2))
	if err != nil || human.Result != publish.ResultStored || human.Counted || human.Settled {
		t.Fatalf("a human's send answered %+v, %v, want stored and not counted", human, err)
	}
	if b := r.budget(); b.Balance != 1 {
		t.Fatalf("the budget holds %+v after a human's send, want it unchanged", b)
	}
}

// libs-v-send-dial, a refusal of the reservation: with a burst of one, a second agent's send is
// refused rate_limited by the real service, and the send returns that refusal as the service
// answered it, its retry_after_ms included, with nothing published. Catches: a send that publishes
// past its sender's budget, and one that hides the service's refusal or its wait.
func TestLibsVSendDialARateLimitedReservationIsTheCallersAndPublishesNothing(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, bus.SenderMessagesPerMinuteEnvVar+"=1", bus.SenderMessageBurstEnvVar+"=1")
	r.position()
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	if _, err := s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 1)); err != nil {
		t.Fatalf("the first send: %v", err)
	}
	_, err := s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 2))
	var refused *nativeclient.ReservationRefused
	if !errors.As(err, &refused) || refused.Refusal.Code != listenerwire.CatchupRefusalRateLimited || refused.Refusal.RetryAfterMs == nil || *refused.Refusal.RetryAfterMs == 0 {
		t.Fatalf("the send past the budget answered %v, want the service's rate_limited refusal with its wait", err)
	}
	if n := r.sentOn(liveSendSubject); n != 1 {
		t.Fatalf("the stream holds %d sends, want only the first", n)
	}
}

// libs-v-send-dial, sends that cannot carry a body: an envelope with no payload, and one whose body
// is past the session's SourceLimit, are refused before anything goes out, as is a body past the
// server's max payload where SourceLimit is unset; the proxy reads no reservation and no publish
// of theirs, and the budget holds no record. Catches: a send that stores an empty message, one
// that leaves the too-large refusal to the stream after reserving budget for it, and one that
// reads no limit where SourceLimit is unset.
func TestLibsVSendDialAnEmptyOrOversizedSendIsRefusedBeforeAnyPublish(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.SourceLimit = 2048 })
	empty := liveSendEnvelope(liveSendSubject, "agent", 1)
	empty.Payload = ""
	_, err := s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), empty)
	refusedAs(t, err, nativeclient.ReasonEmpty)
	large := liveSendEnvelope(liveSendSubject, "agent", 2)
	large.Payload = strings.Repeat("x", 2048)
	_, err = s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), large)
	refusedAs(t, err, publish.ReasonTooLarge)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	unset := r.start([]string{proxy.URL()}, "nativeclient-unset-"+t.Name())
	huge := liveSendEnvelope(liveSendSubject, "agent", 3)
	huge.Payload = strings.Repeat("x", int(r.cluster.Connect(t, 0, r.cluster.Operator).MaxPayload()))
	_, err = unset.Send(testwait.Context(t), liveSendSubject, newSendID(t, unset), huge)
	refusedAs(t, err, publish.ReasonTooLarge)

	subjects := proxy.TakeSubjects(t)
	if n, m := publishedOf(subjects, serviceSubject(t, listenerwire.CatchupVerbReserve, r.ctx)), publishedOf(subjects, liveSendSubject); n != 0 || m != 0 {
		t.Fatalf("the refused sends made %d reservations and %d publishes", n, m)
	}
	if b := r.budget(); b.SessionID != "" {
		t.Fatalf("the refused sends left a budget record %+v", b)
	}
}

// libs-v-send-dial, an ungranted subject: an agent's send to another session's agent subject,
// which the session's grant does not reach, is refused outside_grant at the server's asynchronous
// permissions violation, within its acknowledgement wait, which the session's clock never ends
// here; its reservation is settled refused, which gives the charge back, and the stream holds
// nothing. Catches: an ungranted publish read as an outage once its acknowledgement wait ends,
// which a caller would retry without end, and one settled as uncertain, which keeps a charge for a
// message nothing stored.
func TestLibsVSendDialAnUngrantedSubjectIsRefusedNeverAnOutage(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	subject := contracts.AgentSubject("INFRA", peerSession)
	got := testwait.Receive(t, "the ungranted send, within its acknowledgement wait", liveSendAsync(t, s, newSendID(t, s), liveSendEnvelope(subject, "agent", 1)))
	refusedAs(t, got.err, publish.ReasonOutsideGrant)
	if !got.sent.Counted || !got.sent.Settled || !got.sent.Refunded {
		t.Fatalf("the ungranted send settled %+v, want its charge given back", got.sent)
	}
	if b := r.budget(); b.Balance != 2 || len(b.Reservations) != 0 {
		t.Fatalf("the budget holds %+v, want both messages and no reservation open", b)
	}
	if c := r.countOf(nativeclient.CountNATSError, 1); !strings.Contains(c.Detail, "Permissions Violation") {
		t.Fatalf("the connection's error was counted as %+v", c)
	}
	if n := r.sentOn(subject); n != 0 {
		t.Fatalf("the stream holds %d messages on the ungranted subject", n)
	}
}
