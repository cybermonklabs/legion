//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// retirements is every retirement request partition's owners stored, oldest first, read at
// ENVOY_NOTIFICATIONS' leader.
func (w *world) retirements(t *testing.T, partition uint32) []bus.SubjectMessage {
	t.Helper()
	return w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(uint64(partition)))
}

// requireRetirement fails the test unless msg is the retirement request of sid's context ctx at
// term and revision, with no Nats-Msg-Id, conditional on partition's copy fence at fenceSeq.
func requireRetirement(t *testing.T, msg bus.SubjectMessage, partition uint32, sid, ctx string, term, revision, fenceSeq uint64) {
	t.Helper()
	got, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
	if err != nil {
		t.Fatalf("the retirement request at %d: %v", msg.Sequence, err)
	}
	want := listenerwire.CatchupOwnerRetirementRequest{SessionID: sid, ContextID: ctx, Term: term, Revision: revision}
	if got != want {
		t.Fatalf("the retirement request at %d is %+v, want %+v", msg.Sequence, got, want)
	}
	header := natsgo.Header(msg.Header)
	if id, ok := msg.Header[jetstream.MsgIDHeader]; ok {
		t.Fatalf("the retirement request at %d carries Nats-Msg-Id %q, want none", msg.Sequence, id)
	}
	if got := header.Get(jetstream.ExpectedLastSubjSeqHeader); got != native.FormatSequence(fenceSeq) ||
		!slices.Equal(msg.Header[jetstream.ExpectedLastSubjSeqSubjHeader], []string{native.CopyFenceSubject(uint64(partition))}) {
		t.Fatalf("the retirement request at %d expects %q of %q, want %d of %s", msg.Sequence, got,
			msg.Header[jetstream.ExpectedLastSubjSeqSubjHeader], fenceSeq, native.CopyFenceSubject(uint64(partition)))
	}
}

// An owner's retirement request names the session, the context, the owner's term and the head
// key's revision the owner read, on notifications.envoy.retire.<partition>, with no Nats-Msg-Id,
// conditional on the owner's copy fence. Once a contender has installed its copy fence, the
// former owner's next request is refused and stops that owner, and nothing more is stored. The
// router writes no retirement request.
func TestARetirementRequestIsStoredUnderTheCopyFenceAndAStaleOneStopsItsWriter(t *testing.T) {
	w := startWorld(t)
	const p = 3
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	sidA, ctxA := sid(p), ctxN(1)
	seq, err := a.RequestRetirement(testnats.Context(t), sidA, ctxA, 7)
	if err != nil {
		t.Fatalf("A's retirement request: %v", err)
	}
	requests := w.retirements(t, p)
	if len(requests) != 1 || requests[0].Sequence != seq {
		t.Fatalf("partition %d holds the retirement requests %+v, want the one at %d", p, requests, seq)
	}
	requireRetirement(t, requests[0], p, sidA, ctxA, a.Term(), 7, a.CopyFence().Seq)

	b, _, _ := w.contender(t, 1, config(p, holderB))
	takeKey(t, b)
	if err := b.InstallCopyFence(testnats.Context(t)); err != nil {
		t.Fatalf("B's copy fence: %v", err)
	}
	_, err = a.RequestRetirement(testnats.Context(t), sidA, ctxA, 8)
	requireStop(t, "A's retirement request under its replaced copy fence", err, store.ErrFenceRefused)
	requireStop(t, "A once its retirement request was refused", a.Err(), store.ErrFenceRefused)
	if requests := w.retirements(t, p); len(requests) != 1 {
		t.Fatalf("partition %d holds %d retirement requests after A's stale one, want its first alone", p, len(requests))
	}

	router, _, _ := w.acquire(t, 2, config(listenerwire.RouterSlot, holderC))
	if _, err := router.RequestRetirement(testnats.Context(t), sidA, ctxA, 9); err == nil {
		t.Fatal("the router stored a retirement request")
	}
}

// A retirement request whose answer does not come is kept, and an hour later on the owner's clock
// the owner renews its copy fence once and reads the request back at the stream's leader
// (Owner.ResolveRetirements). Stored, with its acknowledgement lost, it is found, and nothing is to
// be sent again. Never received, it is found nowhere and is to be sent again: the first send, let
// through after the renewal, arrives late under the replaced version and is refused, and the send
// again under the new version stores it, so the partition holds the request once.
func TestARetirementRequestWithNoAnswerIsReadBackAroundACopyFenceRenewal(t *testing.T) {
	w := startWorld(t)
	const p = 4
	sidA, ctxA := sid(p), ctxN(1)

	t.Run("stored, its acknowledgement lost", func(t *testing.T) {
		clk := clocktest.New(retirementStart)
		cfg := config(p, holderA)
		cfg.Clock = clk
		a, _, proxy := w.acquire(t, 0, cfg)
		fence := a.CopyFence().Seq
		next := w.lastSeq(t) + 1
		held := proxy.WithholdPublishAck(bus.Stream, next)
		t.Cleanup(held.Release)
		requestUnanswered(t, a, sidA, ctxA, 1)
		testwait.Receive(t, "the request's acknowledgement held back", held.Held())
		clk.Advance(store.RetirementResolveEvery)
		again, err := a.ResolveRetirements(testnats.Context(t), clk.Now())
		if err != nil {
			t.Fatalf("resolve A's kept retirement request: %v", err)
		}
		if len(again) != 0 {
			t.Fatalf("the owner answered %+v to send again, want none: the request is stored", again)
		}
		if a.CopyFence().Seq == fence {
			t.Fatalf("the copy fence stayed at %d, want it renewed before the read back", fence)
		}
		requests := w.retirements(t, p)
		if len(requests) != 1 || requests[0].Sequence != next {
			t.Fatalf("partition %d holds the retirement requests %+v, want the one at %d alone", p, requests, next)
		}
		requireRetirement(t, requests[0], p, sidA, ctxA, a.Term(), 1, fence)
	})

	t.Run("never received", func(t *testing.T) {
		clk := clocktest.New(retirementStart)
		cfg := config(p, holderB)
		cfg.Clock = clk
		a, _, proxy := w.acquire(t, 1, cfg)
		before := w.retirements(t, p)
		fence := a.CopyFence().Seq
		held := proxy.Withhold(native.RetirementRequestSubject(p), "")
		requestUnanswered(t, a, sidA, ctxA, 2)
		testwait.Receive(t, "the request's first send held back", held.Held())
		clk.Advance(store.RetirementResolveEvery)
		again, err := a.ResolveRetirements(testnats.Context(t), clk.Now())
		if err != nil {
			t.Fatalf("resolve A's kept retirement request: %v", err)
		}
		requireToSendAgain(t, again, sidA, ctxA, 2)
		renewed := a.CopyFence().Seq
		if renewed == fence {
			t.Fatalf("the copy fence stayed at %d, want it renewed before the read back", fence)
		}
		held.Release()
		seq, err := a.RequestRetirement(testnats.Context(t), sidA, ctxA, 2)
		if err != nil || seq == 0 {
			t.Fatalf("A's retirement request sent again answered %d, %v, want it stored", seq, err)
		}
		requests := w.retirements(t, p)
		if len(requests) != len(before)+1 {
			t.Fatalf("partition %d holds %d retirement requests, want one more than %d", p, len(requests), len(before))
		}
		if requests[len(requests)-1].Sequence != seq {
			t.Fatalf("the last retirement request is at %d, want %d", requests[len(requests)-1].Sequence, seq)
		}
		requireRetirement(t, requests[len(requests)-1], p, sidA, ctxA, a.Term(), 2, renewed)
		if err := a.Err(); err != nil {
			t.Fatalf("A stopped: %v", err)
		}
		w.requireOwner(t, p, a.Term(), holderB, listenerwire.FanoutPhaseActive, a)
	})
}

// Three retirement requests whose sends the proxy withholds, so no answer comes to any of them, on
// an owner whose clock the test moves a second at a time for three hours, resolving its kept
// requests each second (Owner.ResolveRetirements) and sending again each it answers, as an owner's
// absence check does while the core still owes them. The owner renews its copy fence only once the
// oldest is an hour old, once for all three, then once each hour: no new copy-fence version in the
// first 59 minutes and one each hour after. Each request is sent once each hour, each time under the
// copy fence the renewal before it installed. Once the proxy lets every held send through, in the
// order they were sent, each late send under a replaced copy fence is refused, so the requests the
// stream stores, once it stores one, are all under the last renewal's fence. The test asks only
// that one of the last sends is stored: let through together, the stream may refuse a conditional
// write that arrives while an earlier one is in flight, and the owner's next resolution reads such
// a request back and has it sent again.
func TestUnansweredRetirementRequestsShareOneCopyFenceRenewalAnHour(t *testing.T) {
	w := startWorld(t)
	const p = 5
	clk := clocktest.New(retirementStart)
	cfg := config(p, holderA)
	cfg.Clock = clk
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 0, trace.Dialer())
	owner, err := store.Acquire(testnats.Context(t), conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition %d: %v", p, err)
	}
	held := proxy.Withhold(native.RetirementRequestSubject(p), "")
	t.Cleanup(held.Drop)
	contexts := []string{ctxN(1), ctxN(2), ctxN(3)}
	for i, cid := range contexts {
		requestUnanswered(t, owner, sid(p), cid, uint64(i+1))
	}
	copyFences := func() int { return len(w.versions(t, bus.Stream, native.CopyFenceSubject(p))) }
	base := copyFences()
	fences := []uint64{owner.CopyFence().Seq}
	for s := 1; s <= 3*3600; s++ {
		clk.Set(retirementStart.Add(time.Duration(s) * time.Second))
		again, err := owner.ResolveRetirements(testnats.Context(t), clk.Now())
		if err != nil {
			t.Fatalf("resolve the kept retirement requests at %d s: %v", s, err)
		}
		if s%3600 != 0 {
			if len(again) != 0 {
				t.Fatalf("at %d s the owner answered %+v to send again, want nothing before the hour", s, again)
			}
			if s == 59*60 && copyFences() != base {
				t.Fatalf("the copy fence holds %d versions at 59 minutes, want the %d it held at the first sends", copyFences(), base)
			}
			continue
		}
		if got, want := copyFences(), base+s/3600; got != want {
			t.Fatalf("the copy fence holds %d versions at %d s, want %d: one renewal each hour", got, s, want)
		}
		fences = append(fences, owner.CopyFence().Seq)
		if len(again) != len(contexts) {
			t.Fatalf("at %d s the owner answered %+v to send again, want each of the %d requests", s, again, len(contexts))
		}
		for _, r := range again {
			requestUnanswered(t, owner, r.Session, r.Context, r.Revision)
		}
	}
	sends := map[uint64][]string{}
	for _, e := range trace.Exchanges() {
		if e.Subject != native.RetirementRequestSubject(p) {
			continue
		}
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](e.Data)
		if err != nil {
			t.Fatalf("decode a retirement request sent: %v", err)
		}
		for _, fence := range fences {
			if bytes.Contains(e.Header, []byte(jetstream.ExpectedLastSubjSeqHeader+": "+strconv.FormatUint(fence, 10)+"\r\n")) {
				sends[fence] = append(sends[fence], request.ContextID)
			}
		}
	}
	for i, fence := range fences {
		if got := slices.Sorted(slices.Values(sends[fence])); !slices.Equal(got, contexts) {
			t.Fatalf("the requests sent under the copy fence at %d, the %d-th, are of the contexts %v, want each of %v once", fence, i, got, contexts)
		}
	}
	held.Release()
	stored := testwait.Until(t, "a request sent last to be stored once the proxy lets the sends through", func() ([]bus.SubjectMessage, bool) {
		requests := w.retirements(t, p)
		return requests, len(requests) > 0
	})
	for _, request := range stored {
		if got := natsgo.Header(request.Header).Get(jetstream.ExpectedLastSubjSeqHeader); got != strconv.FormatUint(fences[len(fences)-1], 10) {
			t.Fatalf("the retirement request at %d is stored under the copy fence at %s, want the last renewal's at %d alone: a late send was stored", request.Sequence, got, fences[len(fences)-1])
		}
	}
}

// A retirement request the stream stores, whose retirement never lands, is published again an hour
// after it was sent, once, at the owner's resolution of its kept requests (Owner.ResolveRetirements),
// which the test makes each second of the owner's clock for two hours, sending again each request
// it answers, as an owner's absence check does while the core still owes it; it is not published
// again before the next hour. No resolution renews the copy fence: no send was left unanswered.
func TestAStoredRetirementRequestIsPublishedAgainEachHourItsRetirementDoesNotLand(t *testing.T) {
	w := startWorld(t)
	const p = 6
	clk := clocktest.New(retirementStart)
	cfg := config(p, holderA)
	cfg.Clock = clk
	owner, _, _ := w.acquire(t, 0, cfg)
	fence := owner.CopyFence().Seq
	if _, err := owner.RequestRetirement(testnats.Context(t), sid(p), ctxN(1), 7); err != nil {
		t.Fatalf("the retirement request: %v", err)
	}
	for s := 1; s <= 2*3600; s++ {
		clk.Set(retirementStart.Add(time.Duration(s) * time.Second))
		again, err := owner.ResolveRetirements(testnats.Context(t), clk.Now())
		if err != nil {
			t.Fatalf("resolve the kept retirement request at %d s: %v", s, err)
		}
		if s%3600 != 0 {
			if len(again) != 0 {
				t.Fatalf("at %d s the owner answered %+v to publish again, want nothing before the hour", s, again)
			}
			continue
		}
		requireToSendAgain(t, again, sid(p), ctxN(1), 7)
		if _, err := owner.RequestRetirement(testnats.Context(t), sid(p), ctxN(1), 7); err != nil {
			t.Fatalf("the retirement request published again at %d s: %v", s, err)
		}
		if got := len(w.retirements(t, p)); got != 1+s/3600 {
			t.Fatalf("partition %d holds %d retirement requests at %d s, want %d: one each hour", p, got, s, 1+s/3600)
		}
	}
	if got := owner.CopyFence().Seq; got != fence {
		t.Fatalf("the copy fence moved from %d to %d, want it kept: every request was answered", fence, got)
	}
}

var retirementStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func requestUnanswered(t *testing.T, owner *store.Owner, sid, cid string, revision uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 200*time.Millisecond)
	defer cancel()
	if seq, err := owner.RequestRetirement(ctx, sid, cid, revision); seq != 0 || err != nil {
		t.Fatalf("the retirement request of %s/%s at %d with no answer answered %d, %v, want it kept with no error", sid, cid, revision, seq, err)
	}
}

func requireToSendAgain(t *testing.T, again []protocol.Write, sid, cid string, revision uint64) {
	t.Helper()
	if len(again) != 1 || again[0].Kind != protocol.WriteRetirement || again[0].Session != sid || again[0].Context != cid || again[0].Revision != revision {
		t.Fatalf("the owner answered %+v to send again, want the retirement request of %s/%s at %d alone", again, sid, cid, revision)
	}
}

func TestAConfiguredRetirementResendWaitsItsOwnInterval(t *testing.T) {
	w := startWorld(t)
	clk := clocktest.New(retirementStart)
	cfg := config(0, holderA)
	cfg.Clock, cfg.RetirementResendEvery = clk, 3*time.Second
	owner, _, _ := w.acquire(t, 0, cfg)
	if _, err := owner.RequestRetirement(testnats.Context(t), sid(0), ctxN(1), 7); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3*time.Second - time.Nanosecond)
	if again, err := owner.ResolveRetirements(testnats.Context(t), clk.Now()); err != nil || len(again) != 0 {
		t.Fatalf("before the configured resend bound: %+v, %v; want none", again, err)
	}
	clk.Advance(time.Nanosecond)
	again, err := owner.ResolveRetirements(testnats.Context(t), clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	requireToSendAgain(t, again, sid(0), ctxN(1), 7)
}
