//go:build natslive

package store_test

import (
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestAnInPlaceRestoreLogsItsLiveWriterAddedContext restores a real mailbox snapshot before
// the live owner's uncommitted drain, so its diagnostic must include that live writer.
func TestAnInPlaceRestoreLogsItsLiveWriterAddedContext(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	var logs logtest.Recorder
	o := confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config {
		cfg.Logger = slog.New(&logs)
		return cfg
	}, reconnecting()...)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	first := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	notifications := w.streamID(t, bus.Stream)
	o.owner.HoldSession(o.c.SID, protocol.HoldUnavailable, o.c.Ctx,
		protocol.Position{StreamID: notifications, Seq: first + 1}, time.Now())
	held := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, held)
	o.owner.EndHoldCause(o.c.SID, protocol.HoldUnavailable, o.c.Ctx)
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	testwait.Until(t, "the live drain's uncommitted copy", func() (bool, bool) {
		if err := o.owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		for _, msg := range w.mailboxItems(t, mailbox) {
			if header := natsgo.Header(msg.Header); header.Get(native.HeaderMarker) == "" && header.Get(native.HeaderSourceSeq) == native.FormatSequence(held) {
				return true, true
			}
		}
		return false, false
	})
	r.restore(t, native.MailboxStream, snap, "live-writer-mailboxes", "live-writer-restore")
	r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
	if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("the live owner's restore: began %t, %v", began, err)
	}
	requireRecoveryContext(t, &logs, o.c.SID, o.c.Ctx, first+1)
}
