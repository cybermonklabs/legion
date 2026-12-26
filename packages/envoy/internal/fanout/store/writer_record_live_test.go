//go:build natslive

package store_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A drain records the range it wrote into each of its session's contexts in that context's state
// key: the hold position it started from and the first and last sequence ENVOY_MAILBOXES
// acknowledged its writes there at, under the stream's identity. The record is settled in the batch
// that ends the hold and is dropped by the first key written four days after. Partition 1's routed
// owner copies s1, holds the session from s1+1, decides s2 held and commits: the context's key holds
// the hold position and no record, since the drain wrote nothing yet. The hold's cause ends and the
// drain copies s2; the next commit settles the drain, and the key records its range from s1+1 at the
// copy's sequence, settled then. A commit four days later drops it.
func TestADrainRecordsItsRangeInItsContextsStateUntilFourDaysAfterItSettles(t *testing.T) {
	w := startWorld(t)
	at := &pointClock{at: time.Date(2026, 12, 25, 10, 58, 30, 0, time.UTC)}
	o := confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.CheckpointEvery = at.clock(), time.Hour
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	notifications, mailboxes := w.streamID(t, bus.Stream), w.streamID(t, native.MailboxStream)
	key := store.ContextPrefix(1) + o.c.SID + "." + o.c.Ctx
	commit := func() listenerwire.FanoutContextState {
		t.Helper()
		if err := o.owner.CommitStep(ctx); err != nil {
			t.Fatalf("commit partition 1: %v", err)
		}
		data, _, ok := w.stateAt(t, key)
		if !ok {
			t.Fatalf("partition 1 holds no state of %s", key)
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](data)
		if err != nil {
			t.Fatalf("decode %s: %v", key, err)
		}
		return value
	}

	s1 := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	o.owner.HoldSession(o.c.SID, protocol.HoldUnavailable, o.c.Ctx, protocol.Position{StreamID: notifications, Seq: s1 + 1}, at.now())
	s2 := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s2)
	if value := commit(); value.HoldSeq == nil || *value.HoldSeq != s1+1 || value.WriterKind != "" {
		t.Fatalf("while the session is held and its drain wrote nothing, the context holds the hold seq %v and the writer %q; want %d and none", value.HoldSeq, value.WriterKind, s1+1)
	}

	o.owner.EndHoldCause(o.c.SID, protocol.HoldUnavailable, o.c.Ctx)
	drained := testwait.Until(t, "the drain to copy s2", func() (uint64, bool) {
		if err := o.owner.Turn(ctx); err != nil {
			t.Fatalf("a turn of the draining owner: %v", err)
		}
		for _, msg := range w.mailboxItems(t, mailbox) {
			if header := natsgo.Header(msg.Header); header.Get(native.HeaderMarker) == "" && header.Get(native.HeaderSourceSeq) == native.FormatSequence(s2) {
				return msg.Sequence, true
			}
		}
		return 0, false
	})
	settled := at.now()
	value := commit()
	if value.HoldSeq != nil || value.WriterKind != listenerwire.FanoutWriterKindDrain || value.WriterStreamID != notifications ||
		value.WriterStartSeq == nil || *value.WriterStartSeq != s1+1 || value.WriterMailboxStreamID != mailboxes ||
		value.WriterFirstSeq == nil || *value.WriterFirstSeq != drained || value.WriterLastSeq == nil || *value.WriterLastSeq != drained ||
		!value.WriterSettledAt.Equal(settled) {
		t.Fatalf("once the drain copied s2 at %d and settled, the context holds\n  %+v\nwant no hold position and the drain's record from s1+1 at %d, %d through %d, settled at %s", drained, value, s1+1, drained, drained, settled)
	}

	at.set(settled.Add(96 * time.Hour))
	if value := commit(); value.WriterKind != "" || value.WriterLastSeq != nil {
		t.Fatalf("four days after the drain settled, the context still holds its record %+v", value)
	}
}
