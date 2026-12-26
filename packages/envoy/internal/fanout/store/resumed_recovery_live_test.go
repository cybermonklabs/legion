//go:build natslive

package store_test

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestAResumedRebuildWalksItsPersistedMailboxFloor restores a real snapshot containing nonce
// copies, commits a rebuild's earlier progress, and resumes under the restored mailbox identity.
func TestAResumedRebuildWalksItsPersistedMailboxFloor(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	arm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	r.register(t, arm, ctxN(1), restoreTopic)
	first := r.processNew(t, arm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, first)
	mailbox := mailboxOf(t, sid(0), ctxN(1))
	second := r.storedSource(t, r.publish(t, restoreTopic, bus.Stream))
	third := r.storedSource(t, r.publish(t, restoreTopic, bus.Stream))
	role := r.roleService(t, 1)
	for _, source := range []protocol.Source{second, third} {
		digest := digestOf(t, "", native.PositionPublicationID(source.StreamID, source.Seq), source.Subject)
		r.roleCopy(t, role, native.FanoutMsgIDPrefix+copyIDOf(t, digest, mailbox))
		storeOne(t, aw, copyTo(source, sid(0), ctxN(1)), source)
	}
	commitRecoveryPoint(t, r, a, aw, third.Seq)
	snap := r.snapshot(t, native.MailboxStream)
	link := r.restore(t, native.MailboxStream, snap, "resume-mailboxes", "resume-restore")
	b, bw := r.owner(t, 1, holderB)
	rec, err := bw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	floor, progress, through := rec.MailboxFloor(), second.Seq, third.Seq
	open := *rec.OpenRebuild()
	open.Progress, open.Through = &progress, &through
	checkpoint := listenerwire.FanoutCheckpoint{
		SourceStreamID: rec.Chain.Identity, SourceSeq: progress, MailboxStreamID: link.To,
		CoveredCopySeq: &link.RestoredThrough, OpenCopyFloorSeq: &floor, OpenRebuild: &open,
	}
	if err := b.Advance(testnats.Context(t), checkpoint, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Recorder
	cfg := config(0, "replica-c")
	cfg.Logger = slog.New(&logs)
	c, _, _ := r.acquire(t, 2, cfg)
	cw := writerOf(t, c, 0)
	resumed, err := cw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	resumed.LogStart(nil)
	resumed.LogStart(nil)
	starts := 0
	for _, record := range logs.Records() {
		if added, ok := recoveryAddedContexts(record); ok {
			starts++
			if added == nil || len(added) != 0 {
				t.Fatalf("the resumed recovery added contexts %+v, want an explicit empty list", added)
			}
		}
	}
	if starts != 1 {
		t.Fatalf("the resumed recovery logged %d complete start records, want one", starts)
	}
	if resumed.After.Seq != second.Seq {
		t.Fatalf("resumed rebuild starts after %d, want its recorded progress %d", resumed.After.Seq, second.Seq)
	}
	state := arm.State()
	state.Applied = resumed.After
	if err := cw.Rebuild(testnats.Context(t), resumed, r.arm(t, cw, resumed.Chain, state)); err != nil {
		t.Fatal(err)
	}
	for _, source := range []protocol.Source{second, third} {
		r.copyIn(t, mailbox, source.StreamID, source.Seq)
	}
}
