//go:build natslive

package nativeclient_test

import (
	"errors"
	"testing"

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
