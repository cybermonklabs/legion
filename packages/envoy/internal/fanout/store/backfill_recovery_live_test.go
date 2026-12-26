//go:build natslive

package store_test

import (
	"bytes"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestARestoreResumesABackfillOpenAtItsSnapshot restores a real snapshot containing a backfill's
// first copy while its larger second copy is refused, then recovers the missing backfill prefix.
func TestARestoreResumesABackfillOpenAtItsSnapshot(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	o := confirmingOwnerIn(t, w)
	ctx := testnats.Context(t)
	start := w.publish(t, restoreTopic, bus.Stream)
	first := w.publish(t, restoreTopic, bus.Stream)
	ack, err := w.writer.Publish(ctx, restoreTopic, bytes.Repeat([]byte("x"), 4096))
	if err != nil {
		t.Fatal(err)
	}
	second := ack.Sequence
	registration := o.c.RegisterTransfer(listenerwire.CatchupHeadTransfer{ID: "0123456789abcdef0123456789abcdef", Start: start}, restoreTopic)
	unlimit := w.limitMessageSize(t, native.MailboxStream, 2048)
	if err := o.owner.Offer(w.storedSource(t, registration)); err != nil {
		t.Fatal(err)
	}
	if err := o.owner.Turn(ctx); err != nil {
		t.Fatal(err)
	}
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	notifications := w.streamID(t, bus.Stream)
	r.copyIn(t, mailbox, notifications, first)
	if o.owner.Settled() >= registration {
		t.Fatal("a refused backfill settled its registration")
	}
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	unlimit()
	testwait.Until(t, "the backfill to finish after its store limit is removed", func() (uint64, bool) {
		if err := o.owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		through := o.owner.Settled()
		return through, through >= registration
	})
	o.offered = o.owner.Seen()
	o.decideThrough(t, o.c.Follow(restoreTopic))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	o.owner.Close()
	r.restore(t, native.MailboxStream, snap, "backfill-restored", "backfill-restore")
	w.limitMessageSize(t, native.MailboxStream, 1<<20)
	conn, proxy := w.rig.ConnectFanout(t, 1)
	b, err := scan.ActivateRouted(ctx, conn, routedConfig(holderB, w.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	for _, seq := range []uint64{first, second} {
		r.copyIn(t, mailbox, notifications, seq)
	}
	for _, msg := range w.mailboxItems(t, mailbox) {
		if h := natsgo.Header(msg.Header); h.Get(native.HeaderMarker) == "" && h.Get(native.HeaderSourceSeq) == native.FormatSequence(second) && !bytes.Equal(msg.Data, bytes.Repeat([]byte("x"), 4096)) {
			t.Fatal("the rebuilt backfill changed its source body")
		}
	}
}
