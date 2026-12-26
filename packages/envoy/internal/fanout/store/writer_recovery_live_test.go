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

// TestARestoreRecoversDrainCopiesBelowItsGlobalPoint restores a real snapshot taken before a
// drain whose later checkpoint lies above the global recovery point.
func TestARestoreRecoversDrainCopiesBelowItsGlobalPoint(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	at := &pointClock{at: time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)}
	o := confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.CheckpointEvery = at.clock(), time.Hour
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, start)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	o.owner.HoldSession(o.c.SID, protocol.HoldUnavailable, o.c.Ctx, protocol.Position{StreamID: notifications, Seq: start + 1}, at.now())
	first := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	second := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, second)
	at.set(at.now().Add(time.Minute))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	role := w.roleService(t, 1)
	for _, source := range []uint64{first, second} {
		digest := digestOf(t, "", native.PositionPublicationID(notifications, source), restoreTopic)
		w.roleCopy(t, role, native.FanoutMsgIDPrefix+copyIDOf(t, digest, mailbox))
	}
	o.owner.EndHoldCause(o.c.SID, protocol.HoldUnavailable, o.c.Ctx)
	testwait.Until(t, "the drain to write both held sources", func() (int, bool) {
		if err := o.owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		copies := 0
		for _, msg := range w.mailboxItems(t, mailbox) {
			if h := natsgo.Header(msg.Header); h.Get(native.HeaderMarker) == "" && (h.Get(native.HeaderSourceSeq) == native.FormatSequence(first) || h.Get(native.HeaderSourceSeq) == native.FormatSequence(second)) {
				copies++
			}
		}
		return copies, copies == 2
	})
	at.set(at.now().Add(time.Minute))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	o.owner.Close()
	r.restore(t, native.MailboxStream, snap, "writer-restored", "writer-restore")
	conn, proxy := w.rig.ConnectFanout(t, 1)
	var logs logtest.Recorder
	cfg := routedConfig(holderB, w.rig.KeepPinned(t, proxy.URL()))
	cfg.Logger = slog.New(&logs)
	b, err := scan.ActivateRouted(ctx, conn, cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	for _, source := range []uint64{first, second} {
		r.copyIn(t, mailbox, notifications, source)
	}
	requireRecoveryContext(t, &logs, o.c.SID, o.c.Ctx, start+1)
}

// TestASettledDrainBeforeTheSnapshotReplaysNothing restores a real snapshot taken after a drain
// settled completely below restored_through; the rebuild does not add that context or duplicate
// its kept copy stored under a purged nonce key.
func TestASettledDrainBeforeTheSnapshotReplaysNothing(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	at := &pointClock{at: time.Date(2026, 12, 25, 11, 30, 0, 0, time.UTC)}
	o := confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.CheckpointEvery = at.clock(), time.Hour
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, start)
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	o.owner.HoldSession(o.c.SID, protocol.HoldUnavailable, o.c.Ctx, protocol.Position{StreamID: notifications, Seq: start + 1}, at.now())
	held := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, held)
	role := w.roleService(t, 1)
	digest := digestOf(t, "", native.PositionPublicationID(notifications, held), restoreTopic)
	w.roleCopy(t, role, native.FanoutMsgIDPrefix+copyIDOf(t, digest, mailbox))
	o.owner.EndHoldCause(o.c.SID, protocol.HoldUnavailable, o.c.Ctx)
	testwait.Until(t, "the drain to write the held source before the snapshot", func() (bool, bool) {
		if err := o.owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		for _, msg := range w.mailboxItems(t, mailbox) {
			if h := natsgo.Header(msg.Header); h.Get(native.HeaderMarker) == "" && h.Get(native.HeaderSourceSeq) == native.FormatSequence(held) {
				return true, true
			}
		}
		return false, false
	})
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	later := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, later)
	at.set(at.now().Add(time.Minute))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	o.owner.Close()
	r.restore(t, native.MailboxStream, snap, "settled-drain-restored", "settled-drain-restore")
	conn, proxy := w.rig.ConnectFanout(t, 1)
	var logs logtest.Recorder
	cfg := routedConfig(holderB, w.rig.KeepPinned(t, proxy.URL()))
	cfg.Logger = slog.New(&logs)
	b, err := scan.ActivateRouted(ctx, conn, cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	r.copyIn(t, mailbox, notifications, held)
	r.copyIn(t, mailbox, notifications, later)
	for _, record := range logs.Records() {
		if added, ok := recoveryAddedContexts(record); ok && len(added) != 0 {
			t.Fatal("a writer settled below the restored tail added its context to the rebuild")
		}
	}
}

func requireRecoveryContext(t *testing.T, logs *logtest.Recorder, session, context string, start uint64) {
	t.Helper()
	starts := 0
	for _, record := range logs.Records() {
		added, ok := recoveryAddedContexts(record)
		if !ok {
			continue
		}
		starts++
		if len(added) != 1 || added[0].Key.Session != session || added[0].Key.Context != context ||
			added[0].Start.Seq != start {
			t.Fatalf("the recovery start added %+v; want only %s/%s from %d", added, session, context, start)
		}
	}
	if starts != 1 {
		t.Fatalf("the recovery logged %d complete start records, want one", starts)
	}
}
