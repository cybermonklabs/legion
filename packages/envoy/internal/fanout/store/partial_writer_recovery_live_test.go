//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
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

// TestAKeptPartialDrainDoesNotHoldAnotherMailboxesRebuildComplete restores a real snapshot taken
// while a drain's larger second copy is refused. The first nonce copy is below global coverage.
func TestAKeptPartialDrainDoesNotHoldAnotherMailboxesRebuildComplete(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	at := &pointClock{at: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	o := confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config {
		cfg.Clock, cfg.CheckpointEvery = at.clock(), time.Hour
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	var free string
	for n := uint32(0); n < 10000; n++ {
		candidate := sid(n)
		if candidate != o.c.SID && native.FanoutPartition(candidate, 2) == 1 {
			free = candidate
			break
		}
	}
	if free == "" {
		t.Fatal("no free session belongs to partition 1")
	}
	freeContext := o.heads.Context(free, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	freeContext.Register(otherTopic)
	offerFrom(t, r, o.owner, o.owner.Seen()+1)
	notifications := w.streamID(t, bus.Stream)
	first := w.publish(t, restoreTopic, bus.Stream)
	o.owner.HoldSession(o.c.SID, protocol.HoldUnavailable, o.c.Ctx, protocol.Position{StreamID: notifications, Seq: first}, at.now())
	o.decide(t, first)
	ack, err := w.writer.Publish(ctx, restoreTopic, bytes.Repeat([]byte("x"), 4096))
	if err != nil {
		t.Fatal(err)
	}
	second := ack.Sequence
	o.decide(t, second)
	mailbox, freeMailbox := mailboxOf(t, o.c.SID, o.c.Ctx), mailboxOf(t, free, freeContext.Ctx)
	role := w.roleService(t, 1)
	digest := digestOf(t, "", native.PositionPublicationID(notifications, first), restoreTopic)
	w.roleCopy(t, role, native.FanoutMsgIDPrefix+copyIDOf(t, digest, mailbox))
	unlimit := w.limitMessageSize(t, native.MailboxStream, 2048)
	o.owner.EndHoldCause(o.c.SID, protocol.HoldUnavailable, o.c.Ctx)
	testwait.Until(t, "the partial drain's first copy", func() (bool, bool) {
		if err := o.owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		for _, msg := range w.mailboxItems(t, mailbox) {
			if h := natsgo.Header(msg.Header); h.Get(native.HeaderMarker) == "" && h.Get(native.HeaderSourceSeq) == native.FormatSequence(first) {
				return true, true
			}
		}
		return false, false
	})
	newest := w.publish(t, otherTopic, bus.Stream)
	o.decide(t, newest)
	at.set(at.now().Add(time.Minute))
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	snap := r.snapshot(t, native.MailboxStream)
	unlimit()
	o.owner.Close()
	r.restore(t, native.MailboxStream, snap, "partial-writer-restored", "partial-writer-restore")
	w.limitMessageSize(t, native.MailboxStream, 1<<20)
	conn, proxy := w.rig.ConnectFanout(t, 1)
	cfg := routedConfig(holderB, w.rig.KeepPinned(t, proxy.URL()))
	var logs logtest.Recorder
	cfg.Logger = slog.New(&logs)
	var blocked atomic.Bool
	blocked.Store(true)
	cfg.HoldHooks.BeforeHeldRead = func(context.Context, uint32, uint64) error {
		if blocked.Load() {
			return fmt.Errorf("the test holds the existing session drain")
		}
		return nil
	}
	acquisition, err := scan.ContendRouted(ctx, conn, cfg, 1)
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
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.FinishRebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if !b.HeldSession(o.c.SID) {
		t.Fatal("the partial writer's existing session hold ended before its drain")
	}
	freeComplete := false
	for _, msg := range w.mailboxItems(t, freeMailbox) {
		freeComplete = freeComplete || natsgo.Header(msg.Header).Get(native.HeaderMarker) == native.MarkerRebuildComplete
	}
	if !freeComplete {
		t.Fatal("the held writer prevented the free mailbox's rebuild_complete")
	}
	if contextCopiesReleased(&logs, mailbox) {
		t.Fatal("global completion released the held session's kept-copy evidence")
	}
	r.copyIn(t, mailbox, notifications, first)
	blocked.Store(false)
	testwait.Until(t, "the held end phase after the drain resumes", func() (bool, bool) {
		if err := b.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		for _, msg := range w.mailboxItems(t, mailbox) {
			if natsgo.Header(msg.Header).Get(native.HeaderMarker) == native.MarkerRebuildComplete {
				return true, true
			}
		}
		return false, false
	})
	for _, source := range []uint64{first, second} {
		r.copyIn(t, mailbox, notifications, source)
	}
	if err := b.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	if b.HeldSession(o.c.SID) {
		t.Fatal("the checkpoint kept the completed session's hold")
	}
	if !contextCopiesReleased(&logs, mailbox) {
		t.Fatal("the checkpoint that removed the hold kept the context's copy evidence")
	}
}

func contextCopiesReleased(logs *logtest.Recorder, mailbox string) bool {
	for _, record := range logs.Records() {
		if record.Message != "a context's kept copies are released" {
			continue
		}
		found := false
		record.Attrs(func(attr slog.Attr) bool {
			found = found || attr.Key == "mailbox" && attr.Value.String() == mailbox
			return true
		})
		if found {
			return true
		}
	}
	return false
}
