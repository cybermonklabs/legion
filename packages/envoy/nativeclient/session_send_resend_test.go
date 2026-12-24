package nativeclient_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/publish"
)

// Resends of one publication on the session rig. A settle that gets no answer can leave its
// reservation open, and the service answers a reservation of the same publication within one
// refill time with the open entry's instance, so a resend's reservation names the earlier
// attempt's instance. The test plays the service's reservation, the stream's answer to each store
// and the service's answer to each settle, or holds that answer back.

// storeAnswer is one answer of the stream to a store, as package publish names it.
type storeAnswer struct {
	name   string
	stored publish.Stored
	err    error
}

// everyStoreAnswer is one answer of each class settleOutcome maps.
var everyStoreAnswer = func() []storeAnswer {
	cause := errors.New("the cause")
	return []storeAnswer{
		{"stored", publish.Stored{Result: publish.ResultStored, Sequence: 4}, nil},
		{"duplicate", publish.Stored{Result: publish.ResultDuplicate, Sequence: 4}, nil},
		{"refused uncaptured", publish.Stored{}, &publish.Refused{Reason: publish.ReasonUncaptured, Err: cause}},
		{"refused outside the grant", publish.Stored{}, &publish.Refused{Reason: publish.ReasonOutsideGrant, Err: cause}},
		{"refused too large", publish.Stored{}, &publish.Refused{Reason: publish.ReasonTooLarge, Err: cause}},
		{"unavailable", publish.Stored{}, &publish.Outage{Reason: publish.ReasonUnavailable, Err: cause}},
		{"stream full", publish.Stored{}, &publish.Outage{Reason: publish.ReasonStreamFull, Err: cause}},
		{"no leader", publish.Stored{}, &publish.Outage{Reason: publish.ReasonNoLeader, Err: cause}},
		{"unconfirmed", publish.Stored{}, &publish.Outage{Reason: publish.ReasonUnconfirmed, Err: cause}},
		{"stream error", publish.Stored{}, &publish.Outage{Reason: publish.ReasonStreamError, Err: cause}},
		{"no acknowledgement", publish.Stored{}, &publish.Outage{Reason: publish.ReasonNoAcknowledgement, Err: cause}},
		{"in process", publish.Stored{}, &publish.Outage{Reason: publish.ReasonInProcess, Err: cause}},
	}
}()

// chargedStoreAnswers are the answers whose settle keeps the charge: the stream holds the
// publication, or may.
var chargedStoreAnswers = []storeAnswer{
	{"no acknowledgement", publish.Stored{}, &publish.Outage{Reason: publish.ReasonNoAcknowledgement, Err: errors.New("no answer")}},
	{"in process", publish.Stored{}, &publish.Outage{Reason: publish.ReasonInProcess, Err: errors.New("in process")}},
	{"duplicate", publish.Stored{Result: publish.ResultDuplicate, Sequence: 3}, nil},
	{"a failure package publish does not name", publish.Stored{}, errors.New("an unnamed failure")},
	{"stored", publish.Stored{Result: publish.ResultStored, Sequence: 3}, nil},
}

// noLeader is the answer of a stream whose group has no leader: a refundable outage, the answer of
// a resend whose stream lost its leader after the first attempt's acknowledgement was lost.
var noLeader = storeAnswer{"no leader", publish.Stored{}, &publish.Outage{Reason: publish.ReasonNoLeader, Err: errors.New("no copy took it")}}

// settleLoss is how the service's answer to a settle stays away: none within StoreAnswer, or a
// refusal.
type settleLoss func(r *sessionRig, call *serviceCall)

var settleLosses = []struct {
	name string
	lose settleLoss
}{
	{"no answer", func(r *sessionRig, _ *serviceCall) { r.clock.Advance(nativeclient.DefaultStoreAnswer) }},
	{"refused unavailable", func(r *sessionRig, call *serviceCall) {
		retry := uint64(1000)
		answerCall(r.t, call, listenerwire.CatchupSettleAnswer{RequestID: decodeCall[listenerwire.CatchupSettleRequest](r.t, call).RequestID,
			Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}})
	}},
}

// resends drives counted attempts of sends on a session rig, numbering the rig's reservations and
// settles: each counted attempt makes one of each.
type resends struct {
	r *sessionRig
	n int
}

// attempt sends env under pid, its reservation answered counted under instance and its store
// answered by answer, and hands its settle request to settle, which answers it or holds the
// answer back. It returns the settle request and what the send returned.
func (a *resends) attempt(pid native.PublicationID, env listenerwire.Envelope, instance string, answer storeAnswer, settle func(*serviceCall)) (listenerwire.CatchupSettleRequest, sendResult) {
	t := a.r.t
	t.Helper()
	a.n++
	a.r.mu.Lock()
	a.r.storeAnswer = func(storeCall) (publish.Stored, error) { return answer.stored, answer.err }
	a.r.mu.Unlock()
	results := sendAsync(t, a.r.s, pid, env)
	call := a.r.sendCall(listenerwire.CatchupVerbReserve, a.n)
	answerCall(t, call, listenerwire.CatchupReserveAnswer{RequestID: decodeCall[listenerwire.CatchupReserveRequest](t, call).RequestID,
		Result: &listenerwire.CatchupReserveResult{Counted: true, Instance: instance}})
	settleCall := a.r.sendCall(listenerwire.CatchupVerbSettle, a.n)
	req := decodeCall[listenerwire.CatchupSettleRequest](t, settleCall)
	settle(settleCall)
	return req, testwait.Receive(t, fmt.Sprintf("send attempt %d", a.n), results)
}

// lost is an attempt whose settle gets no answer it takes, as loss keeps it from one; it fails t
// unless the send reports the charge counted and unsettled.
func (a *resends) lost(pid native.PublicationID, env listenerwire.Envelope, instance string, answer storeAnswer, loss settleLoss) listenerwire.CatchupSettleRequest {
	t := a.r.t
	t.Helper()
	req, got := a.attempt(pid, env, instance, answer, func(call *serviceCall) { loss(a.r, call) })
	if !got.sent.Counted || got.sent.Settled {
		t.Fatalf("the attempt whose settle was lost answered %+v, %v; want a counted, unsettled charge", got.sent, got.err)
	}
	return req
}

// answered is an attempt whose settle the service answers, with no refund where the settle names
// stored or uncertain, and a refund where it names another outcome, as the budget settles each.
func (a *resends) answered(pid native.PublicationID, env listenerwire.Envelope, instance string, answer storeAnswer) (listenerwire.CatchupSettleRequest, sendResult) {
	a.r.t.Helper()
	return a.attempt(pid, env, instance, answer, func(call *serviceCall) {
		outcome := decodeCall[listenerwire.CatchupSettleRequest](a.r.t, call).Outcome
		settled(a.r.t, call, outcome != listenerwire.CatchupSettleStored && outcome != listenerwire.CatchupSettleUncertain)
	})
}

// A resend whose reservation names the instance of an earlier attempt whose settle kept the charge
// (stored, a duplicate, no acknowledgement, in process, or a failure package publish does not name)
// and got no answer, or a refusal, settles uncertain under that instance whatever the stream
// answers it, each class settleOutcome maps; the send still answers the stream's answer, counted
// and settled. Catches: a resend that settles a refundable outcome on the reservation the earlier
// attempt left open, which gives back the only charge of a message the earlier attempt stored or
// may have stored, as after a lost acknowledgement and a lost settle a resend that meets a stream
// with no leader does.
func TestAResendOfAnUncertainAttemptSettlesUncertainWhateverItsAnswer(t *testing.T) {
	t.Parallel()
	for _, first := range chargedStoreAnswers {
		for _, loss := range settleLosses {
			t.Run(first.name+", settle "+loss.name, func(t *testing.T) {
				t.Parallel()
				a := &resends{r: startSessionRig(t, nil, nil)}
				for i, again := range everyStoreAnswer {
					pid := newSendID(t, a.r.s)
					env := sendEnvelope("agent", i)
					instance := id.New()
					a.lost(pid, env, instance, first, loss.lose)
					req, got := a.answered(pid, env, instance, again)
					if req.Outcome != listenerwire.CatchupSettleUncertain || req.Instance != instance || req.PublicationID != pid.Text {
						t.Errorf("the resend answered %s settled %s under %s, want uncertain under the earlier attempt's instance %s",
							again.name, req.Outcome, req.Instance, instance)
					}
					if got.err != again.err || got.sent.Stored != again.stored || !got.sent.Counted || !got.sent.Settled {
						t.Errorf("the resend answered %s returned %+v, %v; want the stream's answer, counted and settled", again.name, got.sent, got.err)
					}
				}
			})
		}
	}
}

// A resend whose own uncertain settle is lost again leaves the next resend under the same instance
// settling uncertain too. Catches: a session that forgets the uncertain attempt once a resend has
// settled it, though that settle never reached the service either.
func TestAResendAfterTwoLostSettlesStillSettlesUncertain(t *testing.T) {
	t.Parallel()
	a := &resends{r: startSessionRig(t, nil, nil)}
	pid := newSendID(t, a.r.s)
	env := sendEnvelope("agent", 1)
	instance := id.New()
	a.lost(pid, env, instance, chargedStoreAnswers[0], settleLosses[0].lose)
	if req := a.lost(pid, env, instance, noLeader, settleLosses[0].lose); req.Outcome != listenerwire.CatchupSettleUncertain {
		t.Fatalf("the first resend settled %s, want uncertain", req.Outcome)
	}
	if req, _ := a.answered(pid, env, instance, noLeader); req.Outcome != listenerwire.CatchupSettleUncertain {
		t.Fatalf("the second resend after two lost settles settled %s, want uncertain", req.Outcome)
	}
}

// An attempt that is no resend of an uncertain attempt with a lost settle settles by its own
// answer, a refundable one refunded: a resend whose reservation names another instance (the
// service charged and dropped the open entry at its refill time), a resend after the earlier
// attempt's uncertain settle was answered (the entry is charged and closed), a resend after an
// earlier attempt whose own answer was refundable, and an attempt after a resend's uncertain settle
// was answered. Catches: a session that settles every resend uncertain, which keeps the charge of a
// reservation the service made anew for a message no attempt stored.
func TestASendThatIsNoResendOfALostUncertainSettleSettlesByItsOwnAnswer(t *testing.T) {
	t.Parallel()
	a := &resends{r: startSessionRig(t, nil, nil)}
	refundable := func(what string, req listenerwire.CatchupSettleRequest, got sendResult) {
		t.Helper()
		if req.Outcome != listenerwire.CatchupSettleRefused || !got.sent.Settled || !got.sent.Refunded {
			t.Fatalf("%s settled %s and returned %+v, want refused and refunded by its own answer", what, req.Outcome, got.sent)
		}
	}

	pid, env, old := newSendID(t, a.r.s), sendEnvelope("agent", 1), id.New()
	a.lost(pid, env, old, chargedStoreAnswers[0], settleLosses[0].lose)
	req, got := a.answered(pid, env, id.New(), noLeader)
	refundable("a resend reserved under another instance", req, got)

	pid, env, instance := newSendID(t, a.r.s), sendEnvelope("agent", 2), id.New()
	if req, _ := a.answered(pid, env, instance, chargedStoreAnswers[0]); req.Outcome != listenerwire.CatchupSettleUncertain {
		t.Fatalf("an attempt with no acknowledgement settled %s, want uncertain", req.Outcome)
	}
	req, got = a.answered(pid, env, instance, noLeader)
	refundable("a resend after an answered uncertain settle", req, got)

	pid, env, instance = newSendID(t, a.r.s), sendEnvelope("agent", 3), id.New()
	if req := a.lost(pid, env, instance, noLeader, settleLosses[0].lose); req.Outcome != listenerwire.CatchupSettleRefused {
		t.Fatalf("an attempt with no leader settled %s, want refused", req.Outcome)
	}
	req, got = a.answered(pid, env, instance, noLeader)
	refundable("a resend after a refundable attempt", req, got)

	pid, env, instance = newSendID(t, a.r.s), sendEnvelope("agent", 4), id.New()
	a.lost(pid, env, instance, chargedStoreAnswers[0], settleLosses[0].lose)
	if req, _ := a.answered(pid, env, instance, noLeader); req.Outcome != listenerwire.CatchupSettleUncertain {
		t.Fatalf("the resend of an uncertain attempt settled %s, want uncertain", req.Outcome)
	}
	req, got = a.answered(pid, env, instance, noLeader)
	refundable("an attempt after the resend's uncertain settle was answered", req, got)
}
