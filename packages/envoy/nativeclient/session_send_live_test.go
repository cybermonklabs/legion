//go:build natslive

package nativeclient_test

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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

// openReservations is how many of b's entries are reservations not yet settled.
func openReservations(b listenerwire.CatchupBudgetRecord) int {
	n := 0
	for _, e := range b.Entries {
		if e.OpenMadeMicros != nil {
			n++
		}
	}
	return n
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

// reservationsSent is each reservation the session sent on its context's reserve subject, as the
// tap read it on the session's wire, decoded, in the order it sent them.
func (r *liveRig) reservationsSent(tap *wireTap) []listenerwire.CatchupReserveRequest {
	r.t.Helper()
	subject := serviceSubject(r.t, listenerwire.CatchupVerbReserve, r.ctx)
	var sent []listenerwire.CatchupReserveRequest
	for _, m := range sentOn(tap.carried.all(), subject) {
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupReserveRequest](m.body)
		if err != nil {
			r.t.Fatalf("the session sent %q on %s, which is no reservation: %v", m.body, subject, err)
		}
		sent = append(sent, request)
	}
	return sent
}

// reservationAnswer is the service's answer to reservation request id, as the tap read it reach
// the session. A Send returns only after its connection has read that answer, so the tap holds it
// by then.
func (r *liveRig) reservationAnswer(tap *wireTap, id string) listenerwire.CatchupReserveAnswer {
	r.t.Helper()
	for _, m := range messagesOf(tap.carried.all(), false) {
		if !bytes.Contains(m.body, []byte(id)) {
			continue
		}
		if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReserveAnswer](m.body); err == nil && answer.RequestID == id {
			return answer
		}
	}
	r.t.Fatalf("no answer of reservation %s reached the session", id)
	return listenerwire.CatchupReserveAnswer{}
}

// libs-v-send-dial, stable publication ids through a lost acknowledgement: the stream stores an
// agent's send whose acknowledgement the proxy holds back; the send ends at its acknowledgement
// wait, on the session's clock, as an outage it settles uncertain under its reservation's
// instance, which keeps the charge and closes the reservation. The caller's retry under the same
// publication id is answered by that reservation, under its instance, with no new charge; the
// stream answers it duplicate with the first copy's sequence, and its duplicate settle gives
// nothing back, since that reservation is settled already: the stream holds one copy, and the
// budget is charged once, with no reservation left open. Catches: a retry under a new id, which
// stores a second copy and charges it again, a lost acknowledgement read as a refusal, which
// refunds a stored message, and a settle under an instance the reservation did not answer, which
// leaves the reservation open.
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
	results := sendAsync(t, s, id, env)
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
	if !again.Counted || !again.Settled || again.Refunded {
		t.Fatalf("the retry settled %+v, want the first reservation's charge kept and nothing given back", again)
	}
	if n := r.sentOn(liveSendSubject); n != 1 {
		t.Fatalf("the stream holds %d copies of the send, want 1", n)
	}
	if b := r.budget(); b.Balance != 1 || len(b.Entries) != 1 || openReservations(b) != 0 {
		t.Fatalf("the budget holds %+v, want one message of two spent, held by one charged entry, and no reservation open", b)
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

	results := sendAsync(t, s, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 1))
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
	unavailable(sendAsync(t, s, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 2)))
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
	if b := r.budget(); b.Balance != 1 || openReservations(b) != 0 {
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

// libs-v-send-dial, the empty-budget case: with a rate of one message a minute and a burst of one,
// a second agent's send finds its sender's budget empty, and the real service answers its
// reservation unavailable with the reason sender_rate_limited and the wait until the budget holds
// one message again. The send returns that retryable outcome, *Unavailable with that reason and
// exactly the wait the service answered, as the session's wire carried it, and publishes nothing:
// the stream's last sequence does not move. The service reads the session's held clock; once the
// test moves that clock by the wait, the caller's send again under the same publication id is
// reserved under that id, stored under it as its Nats-Msg-Id at the stream's next sequence and
// settled stored, and the budget holds that id's charge. Catches: a send that publishes anyway,
// one that draws a new publication id for the send after the wait, and one that reports the empty
// budget as a refusal, which a caller would not send again.
func TestLibsVSendDialAnEmptyBudgetPublishesNothingAndTheSameIDIsReservedAfterTheWait(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Now = r.clock.Now },
		bus.SenderMessagesPerMinuteEnvVar+"=1", bus.SenderMessageBurstEnvVar+"=1")
	r.position()
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	if _, err := s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 1)); err != nil {
		t.Fatalf("the first send: %v", err)
	}
	next := r.nextSequence()
	id := newSendID(t, s)
	env := liveSendEnvelope(liveSendSubject, "agent", 2)
	_, err := s.Send(testwait.Context(t), liveSendSubject, id, env)
	var u *nativeclient.Unavailable
	if !errors.As(err, &u) || u.Reason != listenerwire.CatchupReasonSenderRateLimited {
		t.Fatalf("the send past the budget answered %v, want *Unavailable with the reason sender_rate_limited", err)
	}
	sent := r.reservationsSent(tap)
	if len(sent) != 2 || sent[1].PublicationID != id.Text {
		t.Fatalf("the session sent the reservations %+v, want the first send's and then one under %s", sent, id.Text)
	}
	answer := r.reservationAnswer(tap, sent[1].RequestID)
	if ref := answer.Refusal; ref == nil || ref.Code != listenerwire.CatchupRefusalUnavailable || ref.Reason != listenerwire.CatchupReasonSenderRateLimited ||
		ref.RetryAfterMs == nil || u.RetryAfter != time.Duration(*ref.RetryAfterMs)*time.Millisecond {
		t.Fatalf("the service answered the reservation %+v and the send answered a wait of %s, want unavailable, sender_rate_limited and that wait", answer, u.RetryAfter)
	}
	if got := r.nextSequence(); got != next {
		t.Fatalf("the stream's next sequence moved from %d to %d over the send past the budget, want nothing published", next, got)
	}

	r.clock.Advance(u.RetryAfter)
	again, err := s.Send(testwait.Context(t), liveSendSubject, id, env)
	if err != nil || again.Result != publish.ResultStored || again.Sequence != next || !again.Counted || !again.Settled || again.Refunded {
		t.Fatalf("the send after the wait answered %+v, %v, want stored at %d, counted and settled with its charge kept", again, err, next)
	}
	if sent := r.reservationsSent(tap); len(sent) != 3 || sent[2].PublicationID != id.Text {
		t.Fatalf("the session sent the reservations %+v, want a third under %s after the wait", sent, id.Text)
	}
	stored, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), bus.Stream, again.Sequence)
	if err != nil {
		t.Fatalf("read the send after the wait: %v", err)
	}
	if got := nats.Header(stored.Header).Get(jetstream.MsgIDHeader); stored.Subject != liveSendSubject || got != id.Text {
		t.Fatalf("the stream holds %s under id %q at %d, want %s under %q", stored.Subject, got, again.Sequence, liveSendSubject, id.Text)
	}
	digest, err := listenerwire.CatchupBudgetKeyDigest(liveSession, id.Text)
	if err != nil {
		t.Fatal(err)
	}
	b := r.budget()
	if !slices.ContainsFunc(b.Entries, func(e listenerwire.CatchupBudgetEntry) bool { return e.KeyDigest == digest }) || openReservations(b) != 0 {
		t.Fatalf("the budget holds %+v, want the charge of %s and no reservation open", b, id.Text)
	}
}

// libs-v-send-dial, sends that cannot carry a message: an envelope with no text to read, a blank
// payload_summary and no payload, which fails the envelope's validation, and one whose body is
// past the session's SourceLimit, are refused before anything goes out, as is a body past the
// server's max payload where SourceLimit is unset; the proxy reads no reservation and no publish
// of theirs, and the budget holds no record. Catches: a send that stores a message with no text,
// one that leaves the too-large refusal to the stream after reserving budget for it, and one that
// reads no limit where SourceLimit is unset.
func TestLibsVSendDialAnEmptyOrOversizedSendIsRefusedBeforeAnyPublish(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.SourceLimit = 2048 })
	empty := liveSendEnvelope(liveSendSubject, "agent", 1)
	empty.PayloadSummary, empty.Payload = " ", ""
	_, err := s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), empty)
	refusedAs(t, err, publish.ReasonEnvelope)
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
	if b := r.budget(); b.RefilledMicros != 0 {
		t.Fatalf("the refused sends left a budget record %+v", b)
	}
}

// libs-v-send-dial, a one-line send: a one-line message's text is its payload_summary alone, so
// contracts.MessageEnvelope, which the listener builds every message with, gives its envelope no
// payload and no payload_ref. The session's Send of that envelope is stored: the stream holds
// exactly one copy on the subject, under the send's publication id, its body the envelope's JSON.
// The test plays fan-out and stores that copy in the context's mailbox (liveRig.copyIn), and the
// host is shown it once, its envelope the one sent, with the payload_summary as its text and no
// payload. Catches: a send that refuses an envelope with no payload as empty, which turns away
// every one-line message, and one that changes the summary or adds a payload on the way.
func TestLibsVSendDialAOneLineSendIsStoredOnceAndShownToTheHostWithItsSummaryAsItsText(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	const text = "the deploy finished"
	env := contracts.MessageEnvelope(contracts.Message{Text: text}, liveSendSubject, "one-line-dedupe")
	if env.PayloadSummary != text || env.Payload != "" || env.PayloadRef != "" {
		t.Fatalf("contracts.MessageEnvelope built %+v, want %q as its payload_summary and no payload or payload_ref", env, text)
	}
	id := newSendID(t, s)
	sent, err := s.Send(testwait.Context(t), liveSendSubject, id, env)
	if err != nil || sent.Result != publish.ResultStored {
		t.Fatalf("the one-line send answered %+v, %v, want stored", sent, err)
	}
	if n := r.sentOn(liveSendSubject); n != 1 {
		t.Fatalf("the stream holds %d messages on %s after the one-line send, want 1", n, liveSendSubject)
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
		t.Fatalf("the stream holds %q at %d under id %q, want the envelope %q at %d under %q", msg.Data, msg.Sequence, msg.Header.Get(jetstream.MsgIDHeader), body, sent.Sequence, id.Text)
	}

	seq := r.copyIn(r.ctx, publication{n: 1, sender: liveSession, id: id, subject: liveSendSubject, source: "source-stream", sourceSeq: msg.Sequence, body: msg.Data}, "")
	r.hostShown(0, fmt.Sprintf("copy %d %s", seq, env.EventID))
	calls := r.host.calls.all()
	if len(calls) != 1 {
		t.Fatalf("the host was shown %q, want the one-line send alone", shown(calls))
	}
	env.Format = 1
	if got := calls[0].copy.Envelope; got.PayloadSummary != text || got.Payload != "" || got.PayloadRef != "" || !reflect.DeepEqual(got, env) {
		t.Fatalf("the host was shown the envelope %+v, want the one sent, %+v, with %q as its payload_summary and no payload", got, env, text)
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
	got := testwait.Receive(t, "the ungranted send, within its acknowledgement wait", sendAsync(t, s, newSendID(t, s), liveSendEnvelope(subject, "agent", 1)))
	refusedAs(t, got.err, publish.ReasonOutsideGrant)
	if !got.sent.Counted || !got.sent.Settled || !got.sent.Refunded {
		t.Fatalf("the ungranted send settled %+v, want its charge given back", got.sent)
	}
	if b := r.budget(); b.Balance != 2 || len(b.Entries) != 0 {
		t.Fatalf("the budget holds %+v, want both messages and no reservation", b)
	}
	if c := r.countOf(nativeclient.CountNATSError, 1); !strings.Contains(c.Detail, "Permissions Violation") {
		t.Fatalf("the connection's error was counted as %+v", c)
	}
	if n := r.sentOn(subject); n != 0 {
		t.Fatalf("the stream holds %d messages on the ungranted subject", n)
	}
}
