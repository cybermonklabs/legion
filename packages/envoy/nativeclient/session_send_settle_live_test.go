//go:build natslive

package nativeclient_test

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/publish"
)

func TestCell5ALostAcknowledgementAndSettleKeepOneSenderBudgetCharge(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Now = r.clock.Now },
		bus.SenderMessagesPerMinuteEnvVar+"=1", bus.SenderMessageBurstEnvVar+"=1")
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	r.view(s, "the initial tail answer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	sequence := r.nextSequence()
	ack := proxy.WithholdPublishAck(bus.Stream, sequence)
	settle := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbSettle, r.ctx), "")
	id := newSendID(t, s)
	env := liveSendEnvelope(liveSendSubject, "agent", 1)
	results := sendAsync(t, s, id, env)
	testwait.Receive(t, "the stored send's withheld acknowledgement", ack.Held())
	r.clock.Advance(nativeclient.DefaultStoreAnswer)
	testwait.Receive(t, "the first settle before catch-up receives it", settle.Held())
	proxy.Cut()
	r.view(s, "the disconnected session", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	first := testwait.Receive(t, "the send whose acknowledgement and settle were lost", results)
	var outage *publish.Outage
	if !errors.As(first.err, &outage) || outage.Reason != publish.ReasonNoAcknowledgement || !first.sent.Counted || first.sent.Settled {
		t.Fatalf("the first send answered %+v, %v; want no acknowledgement and an unsettled charge", first.sent, first.err)
	}
	if b := r.budget(); b.Balance != 0 || openReservations(b) != 1 {
		t.Fatalf("the lost settle left budget %+v; want the sole charge reserved and open", b)
	}
	ack.Release()
	settle.Release()
	proxy.Restore()
	r.clock.Advance(liveReconnect)
	r.view(s, "the reconnected session's tail answer", func(v nativeclient.ContextView) bool {
		return v.Subscribed && v.Held != "" && !v.Reading
	})
	again, err := s.Send(testwait.Context(t), liveSendSubject, id, env)
	if err != nil || again.Result != publish.ResultDuplicate || again.Sequence != sequence || !again.Counted || !again.Settled {
		t.Fatalf("the resend answered %+v, %v; want a counted, settled duplicate of %d", again, err, sequence)
	}
	reservations := r.reservationsSent(tap)
	if len(reservations) != 2 {
		t.Fatalf("the send and resend made %d reservations; want 2", len(reservations))
	}
	firstReservation := r.reservationAnswer(tap, reservations[0].RequestID)
	secondReservation := r.reservationAnswer(tap, reservations[1].RequestID)
	if firstReservation.Result == nil || secondReservation.Result == nil || firstReservation.Result.Instance != secondReservation.Result.Instance {
		t.Fatalf("the resend did not reuse the open reservation: first %+v, second %+v", firstReservation, secondReservation)
	}
	_, err = s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 2))
	var unavailable *nativeclient.Unavailable
	if !errors.As(err, &unavailable) || unavailable.Reason != listenerwire.CatchupReasonSenderRateLimited {
		t.Errorf("the next publication was immediately affordable: %v; resend refunded=%v", err, again.Refunded)
	}
	if b := r.budget(); b.Balance != 0 || len(b.Entries) != 1 || openReservations(b) != 0 {
		t.Errorf("the budget after the resend and next publication is %+v; want one closed charge and no balance", b)
	}
	if n := r.sentOn(liveSendSubject); n != 1 {
		t.Errorf("the stream holds %d publications before refill; want only the original", n)
	}
	for _, message := range sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbSettle, r.ctx)) {
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupSettleRequest](message.body)
		if err != nil {
			t.Fatal(err)
		}
		if request.PublicationID == id.Text && request.Outcome != listenerwire.CatchupSettleUncertain {
			t.Errorf("the sender's own attempt settled %s; want uncertain", request.Outcome)
		}
	}
}

func (r *liveRig) settlesOf(tap *wireTap, publicationID string) []listenerwire.CatchupSettleRequest {
	r.t.Helper()
	var settles []listenerwire.CatchupSettleRequest
	for _, message := range sentOn(tap.carried.all(), serviceSubject(r.t, listenerwire.CatchupVerbSettle, r.ctx)) {
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupSettleRequest](message.body)
		if err != nil {
			r.t.Fatalf("the session sent a settle that does not decode: %v", err)
		}
		if request.PublicationID == publicationID {
			settles = append(settles, request)
		}
	}
	return settles
}

// An agent's send whose connection is lost after its publish went out, while it waits for the
// stream's acknowledgement, is uncertain: the stream stored the message, and the attempt's settle
// is lost with the connection. The session's clock does not move until the session dials again.
// The caller then sends again under the same publication id: the service answers the reservation
// with the instance the lost settle left open, the proxy holds the resend's publish back, and the
// test sends the stream, under the resend's reply subject, a copy whose Nats-TTL header is
// malformed, which the stream refuses before its duplicate check and stores nothing of: a
// refundable answer, as a stream between leaders gives. The resend settles uncertain and gives
// nothing back, so the next publication finds the budget empty. Catches: a connection lost after
// the publish read as a refusal before the server, which lets a refundable resend give back the
// only charge of a stored message.
func TestAConnectionLostAfterAStoredPublishKeepsTheSendsOneSenderBudgetCharge(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Now = r.clock.Now },
		bus.SenderMessagesPerMinuteEnvVar+"=1", bus.SenderMessageBurstEnvVar+"=1")
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	r.view(s, "the initial tail answer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	sequence := r.nextSequence()
	ack := proxy.WithholdPublishAck(bus.Stream, sequence)
	id := newSendID(t, s)
	env := liveSendEnvelope(liveSendSubject, "agent", 1)
	results := sendAsync(t, s, id, env)
	testwait.Receive(t, "the stored send's withheld acknowledgement", ack.Held())
	proxy.Cut()
	r.view(s, "the disconnected session", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	first := testwait.Receive(t, "the send whose connection was lost before its acknowledgement", results)
	if first.err == nil || !first.sent.Counted || first.sent.Settled {
		t.Fatalf("the first send answered %+v, %v; want a failure, its charge counted, and its settle lost with the connection", first.sent, first.err)
	}
	var lost *publish.Outage
	if !errors.As(first.err, &lost) || lost.Reason != publish.ReasonNoAcknowledgement {
		t.Errorf("the send whose connection was lost after its publish answered %v; want no acknowledgement, since the stream may hold it", first.err)
	}
	ack.Drop()
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	stored, err := stream.GetLastMsgForSubject(testwait.Context(t), liveSendSubject)
	if err != nil {
		t.Fatalf("read the stream's last message on %s: %v", liveSendSubject, err)
	}
	if stored.Sequence != sequence || stored.Header.Get(jetstream.MsgIDHeader) != id.Text {
		t.Fatalf("the stream's last message on %s is %d under id %q; want the first attempt at %d under %s",
			liveSendSubject, stored.Sequence, stored.Header.Get(jetstream.MsgIDHeader), sequence, id.Text)
	}
	if b := r.budget(); b.Balance != 0 || len(b.Entries) != 1 || openReservations(b) != 1 {
		t.Fatalf("the lost settle left budget %+v; want the first attempt's one charge, reserved and open", b)
	}

	retry := proxy.Withhold(liveSendSubject, id.Text)
	proxy.Restore()
	r.clock.Advance(liveReconnect)
	r.view(s, "the reconnected session's tail answer", func(v nativeclient.ContextView) bool {
		return v.Subscribed && v.Held != "" && !v.Reading
	})
	resent := sendAsync(t, s, id, env)
	testwait.Receive(t, "the resend's publish, held back before the stream", retry.Held())
	reply, _ := retry.Request()
	retry.Drop()
	if reply == "" {
		t.Fatal("the resend's held publish names no reply subject")
	}
	body, err := publish.EnvelopeBody(liveSendSubject, env)
	if err != nil {
		t.Fatalf("the envelope's body: %v", err)
	}
	answerer := r.cluster.Connect(t, 1, r.cluster.Session(t, liveSession, r.ctx))
	refused := &nats.Msg{Subject: liveSendSubject, Reply: reply, Header: nats.Header{jetstream.MsgTTLHeader: []string{"not-a-ttl"}}, Data: body}
	if err := answerer.PublishMsg(refused); err != nil {
		t.Fatalf("send the stream the copy it refuses: %v", err)
	}
	again := testwait.Receive(t, "the resend's answer, the stream's refusal of the copy", resent)
	var streamError *publish.Outage
	if !errors.As(again.err, &streamError) || streamError.Reason != publish.ReasonStreamError || !again.sent.Counted || !again.sent.Settled {
		t.Fatalf("the resend answered %+v, %v; want the stream's error answer (stream_error), counted, its settle answered", again.sent, again.err)
	}
	if n := r.sentOn(liveSendSubject); n != 1 {
		t.Fatalf("the stream holds %d messages on %s; want only the first attempt's", n, liveSendSubject)
	}
	reservations := r.reservationsSent(tap)
	if len(reservations) != 2 || reservations[0].PublicationID != id.Text || reservations[1].PublicationID != id.Text {
		t.Fatalf("the session sent the reservations %+v; want the first attempt's and the resend's, both under %s", reservations, id.Text)
	}
	firstReservation := r.reservationAnswer(tap, reservations[0].RequestID)
	secondReservation := r.reservationAnswer(tap, reservations[1].RequestID)
	if firstReservation.Result == nil || secondReservation.Result == nil || firstReservation.Result.Instance != secondReservation.Result.Instance {
		t.Fatalf("the resend's reservation did not reuse the open one: first %+v, second %+v", firstReservation, secondReservation)
	}
	settles := r.settlesOf(tap, id.Text)
	if len(settles) == 0 {
		t.Fatalf("no settle of %s reached the session's wire", id.Text)
	}

	if again.sent.Refunded {
		t.Errorf("the resend gave back the only charge of the message the stream holds at %d; want the charge kept", sequence)
	}
	if settles[0].Outcome != listenerwire.CatchupSettleUncertain {
		t.Errorf("the first settle of %s on the wire carried %s (all: %+v); want uncertain, since the attempt whose connection was lost after its publish left the message at %d",
			id.Text, settles[0].Outcome, settles, sequence)
	}
	digest, err := listenerwire.CatchupBudgetKeyDigest(liveSession, id.Text)
	if err != nil {
		t.Fatalf("the budget key of %s: %v", id.Text, err)
	}
	if b := r.budget(); b.Balance != 0 || len(b.Entries) != 1 || b.Entries[0].KeyDigest != digest || openReservations(b) != 0 {
		t.Errorf("after the resend the budget holds %+v; want the one charge of %s kept and closed, and no balance", b, id.Text)
	}
	_, err = s.Send(testwait.Context(t), liveSendSubject, newSendID(t, s), liveSendEnvelope(liveSendSubject, "agent", 2))
	var unavailable *nativeclient.Unavailable
	if !errors.As(err, &unavailable) || unavailable.Reason != listenerwire.CatchupReasonSenderRateLimited {
		t.Errorf("the next publication was affordable (%v): the stored send's one charge was given back", err)
	}
}

// A duplicate answer to a send this session made no earlier attempt of settles stored and keeps
// the charge. An earlier session under the same session id stored the send, and its settle never
// reached the service, so the budget holds the publication's reservation open; that session ends,
// and a new one sends again under the same publication id. The service answers its reservation with
// the open instance, and the stream answers duplicate. The new session holds no record of an
// earlier attempt, so it cannot tell that copy from another process's attempt, and settles the
// reservation stored, which closes it charged: the next publication finds the budget empty.
// Catches: a duplicate with no earlier attempt of the session settled as a refundable duplicate,
// which gives back the only charge of the message the stream holds.
func TestADuplicateOfAnEarlierSessionsSendSettlesStoredAndKeepsItsCharge(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Now = r.clock.Now },
		bus.SenderMessagesPerMinuteEnvVar+"=1", bus.SenderMessageBurstEnvVar+"=1")
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	earlier := r.start([]string{proxy.URL()}, "nativeclient-earlier-"+t.Name())
	r.view(earlier, "the earlier session's tail answer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	settle := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbSettle, r.ctx), "")
	id := newSendID(t, earlier)
	env := liveSendEnvelope(liveSendSubject, "agent", 1)
	results := sendAsync(t, earlier, id, env)
	testwait.Receive(t, "the earlier session's settle held back", settle.Held())
	r.clock.Advance(nativeclient.DefaultStoreAnswer)
	first := testwait.Receive(t, "the earlier session's send", results)
	if first.err != nil || first.sent.Result != publish.ResultStored || !first.sent.Counted || first.sent.Settled {
		t.Fatalf("the earlier session's send answered %+v, %v; want stored, its charge counted and its settle unanswered", first.sent, first.err)
	}
	settle.Drop()
	if err := earlier.Close(); err != nil {
		t.Fatalf("close the earlier session: %v", err)
	}
	held := r.budget()
	if held.Balance != 0 || len(held.Entries) != 1 || openReservations(held) != 1 {
		t.Fatalf("the lost settle left budget %+v; want the send's one charge, reserved and open", held)
	}
	instance := held.Entries[0].Instance

	tap := newWireTap()
	later := r.startWith(r.cluster.URLs(), "nativeclient-later-"+t.Name(), tap.on)
	r.view(later, "the later session's tail answer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	again, err := later.Send(testwait.Context(t), liveSendSubject, id, env)
	if err != nil || again.Result != publish.ResultDuplicate || again.Sequence != first.sent.Sequence || !again.Counted || !again.Settled {
		t.Fatalf("the later session's send answered %+v, %v; want a counted, settled duplicate of %d", again, err, first.sent.Sequence)
	}
	settles := r.settlesOf(tap, id.Text)
	if len(settles) != 1 || settles[0].Instance != instance {
		t.Fatalf("the later session settled %+v; want one settle under the open instance %s", settles, instance)
	}

	if again.Refunded {
		t.Errorf("the later session's duplicate gave back the only charge of the message the stream holds at %d", first.sent.Sequence)
	}
	if settles[0].Outcome != listenerwire.CatchupSettleStored {
		t.Errorf("the later session's duplicate settled %s; want stored", settles[0].Outcome)
	}
	if b := r.budget(); b.Balance != 0 || len(b.Entries) != 1 || b.Entries[0].Instance != instance || openReservations(b) != 0 {
		t.Errorf("after the duplicate the budget holds %+v; want the one charge under %s kept and closed, and no balance", b, instance)
	}
	_, err = later.Send(testwait.Context(t), liveSendSubject, newSendID(t, later), liveSendEnvelope(liveSendSubject, "agent", 2))
	var unavailable *nativeclient.Unavailable
	if !errors.As(err, &unavailable) || unavailable.Reason != listenerwire.CatchupReasonSenderRateLimited {
		t.Errorf("the next publication was affordable (%v): the stored send's one charge was given back", err)
	}
}
