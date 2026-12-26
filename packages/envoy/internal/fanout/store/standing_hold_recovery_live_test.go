//go:build natslive

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestAStandingHoldDoesNotMoveTheGlobalRecoveryStart restores a real snapshot while one hold
// stands across every point. The untouched hold contributes no writer range and moves no global start.
func TestAStandingHoldDoesNotMoveTheGlobalRecoveryStart(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	at := &pointClock{at: time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)}
	o := confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.CheckpointEvery = at.clock(), time.Hour
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, start)
	o.owner.HoldSession(o.c.SID, protocol.HoldUnavailable, o.c.Ctx, protocol.Position{StreamID: notifications, Seq: start + 1}, at.now())
	first := w.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	at.set(at.now().Add(time.Minute))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	o.decide(t, w.publish(t, restoreTopic, bus.Stream))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	o.owner.Close()
	r.restore(t, native.MailboxStream, snap, "standing-hold-mailboxes", "standing-hold-restore")
	conn, proxy := w.rig.ConnectFanout(t, 1)
	acquisition, err := scan.ContendRouted(ctx, conn, routedConfig(holderB, w.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(acquisition.Close)
	for _, step := range []func(context.Context) error{acquisition.TakeOwnerKey, acquisition.InstallCopyFence, acquisition.InstallMailboxFence, acquisition.InstallControlFence} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	b, err := acquisition.Activate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b.Seen() != first {
		t.Fatalf("standing hold moved the global rebuild start to %d, want point at %d above the hold start %d", b.Seen(), first, start+1)
	}
}
