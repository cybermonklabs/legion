//go:build natslive

package store_test

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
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

// A retirement request whose answer does not come is read back at the stream's leader. Stored,
// with its acknowledgement lost, it is taken as stored, and the owner's copy fence is not renewed.
// Never received, it is found nowhere: the owner renews its copy fence, finds it nowhere again,
// and sends it once more under the new version, which stores it; the first send, arriving late
// under the replaced version, is refused, so the partition holds the request once.
func TestARetirementRequestWithNoAnswerIsReadBackAroundACopyFenceRenewal(t *testing.T) {
	w := startWorld(t)
	const p = 4
	sidA, ctxA := sid(p), ctxN(1)

	t.Run("stored, its acknowledgement lost", func(t *testing.T) {
		a, _, proxy := w.acquire(t, 0, config(p, holderA))
		fence := a.CopyFence().Seq
		next := w.lastSeq(t) + 1
		held := proxy.WithholdPublishAck(bus.Stream, next)
		t.Cleanup(held.Release)
		done := make(chan uint64, 1)
		go func() {
			seq, err := a.RequestRetirement(testnats.Context(t), sidA, ctxA, 1)
			if err != nil {
				t.Errorf("A's retirement request with its acknowledgement lost: %v", err)
			}
			done <- seq
		}()
		testwait.Receive(t, "the request's acknowledgement held back", held.Held())
		if seq := testwait.Receive(t, "A's retirement request to be read back", done); seq != next {
			t.Fatalf("A's request answered %d, want the stored %d", seq, next)
		}
		requests := w.retirements(t, p)
		if len(requests) != 1 {
			t.Fatalf("partition %d holds %d retirement requests, want one", p, len(requests))
		}
		requireRetirement(t, requests[0], p, sidA, ctxA, a.Term(), 1, fence)
		if a.CopyFence().Seq != fence {
			t.Fatalf("the copy fence moved from %d to %d, though the request was found stored", fence, a.CopyFence().Seq)
		}
	})

	t.Run("never received", func(t *testing.T) {
		a, _, proxy := w.acquire(t, 1, config(p, holderB))
		before := w.retirements(t, p)
		fence := a.CopyFence().Seq
		held := proxy.Withhold(native.RetirementRequestSubject(p), "")
		done := make(chan uint64, 1)
		go func() {
			seq, err := a.RequestRetirement(testnats.Context(t), sidA, ctxA, 2)
			if err != nil {
				t.Errorf("A's retirement request with its first send lost: %v", err)
			}
			done <- seq
		}()
		testwait.Receive(t, "the request's first send held back", held.Held())
		renewed := testwait.Until(t, "the owner to renew its copy fence before it sends again", func() (uint64, bool) {
			versions := w.versions(t, bus.Stream, native.CopyFenceSubject(p))
			if len(versions) == 0 {
				return 0, false
			}
			last := versions[len(versions)-1].seq
			return last, last > fence
		})
		held.Release()
		seq := testwait.Receive(t, "A's retirement request to be sent again", done)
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
