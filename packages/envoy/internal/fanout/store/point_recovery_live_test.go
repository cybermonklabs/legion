//go:build natslive

package store_test

import (
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAMailboxRestoreStartsAtItsNewestQualifyingRecoveryPoint(t *testing.T) {
	r := startRestoreRig(t)
	at := &pointClock{at: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	cfg := config(0, holderA)
	cfg.Clock = at.clock()
	a, _, _ := r.acquire(t, 0, cfg)
	aw := writerOf(t, a, 0)
	arm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	r.register(t, arm, ctxN(1), restoreTopic)
	s1 := r.processNew(t, arm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s1)
	first := r.points(t, 0)
	if len(first) != 1 {
		t.Fatalf("the first commit stored %d recovery points, want one", len(first))
	}
	r.publish(t, "notifications.team.unfollowed", bus.Stream)
	s2 := r.processNew(t, arm, restoreTopic)
	snap := r.snapshot(t, native.MailboxStream)
	at.set(at.now().Add(time.Minute))
	s3 := r.processNew(t, arm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s3)
	link := r.restore(t, native.MailboxStream, snap, "point-mailboxes", "point-restore")
	_, bw := r.owner(t, 1, holderB)
	rec, err := bw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if rec.After.Seq != s1 || rec.After.Seq >= s2 {
		t.Fatalf("the restore through %d starts after %d, want the newest qualifying point at %d, before the uncheckpointed copy at %d", link.RestoredThrough, rec.After.Seq, s1, s2)
	}
}

func TestARestoreBeforeEveryRecoveryPointWarnsAndStartsAtTheRetentionFloor(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	arm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	r.register(t, arm, ctxN(1), restoreTopic)
	s1 := r.processNew(t, arm, restoreTopic)
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.processNew(t, arm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s2)
	link := r.restore(t, native.MailboxStream, snap, "old-point-mailboxes", "old-point-restore")
	var logs logtest.Recorder
	cfg := config(0, holderB)
	cfg.Logger = slog.New(&logs)
	b, _, _ := r.acquire(t, 1, cfg)
	bw := writerOf(t, b, 0)
	rec, err := bw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	rec.LogStart(nil)
	rec.LogStart(nil)
	status, err := r.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatal(err)
	}
	floor := max(status.FirstSequence, 1) - 1
	if rec.After.Seq != floor || rec.After.Seq >= s1 {
		t.Fatalf("restore older than every point starts after %d, want the retention floor %d before s1 at %d", rec.After.Seq, floor, s1)
	}
	var warnings []slog.Record
	for _, record := range logs.Records() {
		if record.Level == slog.LevelWarn {
			warnings = append(warnings, record)
		}
	}
	if len(warnings) != 1 {
		t.Fatalf("the recovery logged %d warnings, want one fallback warning", len(warnings))
	}
	attrs := map[string]uint64{}
	warnings[0].Attrs(func(attr slog.Attr) bool {
		if attr.Value.Kind() == slog.KindUint64 {
			attrs[attr.Key] = attr.Value.Uint64()
		}
		return true
	})
	if attrs["restored_through"] != link.RestoredThrough || attrs["floor"] != floor || attrs["oldest_point"] != s2 {
		t.Fatalf("the fallback warning carries %v, want restored_through=%d floor=%d oldest_point=%d", attrs, link.RestoredThrough, floor, s2)
	}
	added, ok := recoveryAddedContexts(warnings[0])
	if !ok || added == nil || len(added) != 0 {
		t.Fatalf("the fallback warning has added contexts %#v, present %t; want an explicit empty list", added, ok)
	}
}

func TestTheMailboxWalkKeepsOutOfOrderCopiesBelowTheNewestCopy(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	arm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	r.register(t, arm, ctxN(1), restoreTopic)
	s0 := r.processNew(t, arm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s0)
	s1 := r.storedSource(t, r.publish(t, restoreTopic, bus.Stream))
	s2 := r.storedSource(t, r.publish(t, restoreTopic, bus.Stream))
	s3 := r.storedSource(t, r.publish(t, restoreTopic, bus.Stream))
	mailbox := mailboxOf(t, sid(0), ctxN(1))
	role := r.roleService(t, 1)
	for _, src := range []protocol.Source{s1, s2, s3} {
		digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
		r.roleCopy(t, role, native.FanoutMsgIDPrefix+copyIDOf(t, digest, mailbox))
	}
	for _, src := range []protocol.Source{s2, s1, s3} {
		storeOne(t, aw, copyTo(src, sid(0), ctxN(1)), src)
	}
	commitRecoveryPoint(t, r, a, aw, s3.Seq)
	if keys := r.nonceKeys(t, 0); len(keys) != 0 {
		t.Fatalf("committed source still owns nonce keys: %v", keys)
	}
	snap := r.snapshot(t, native.MailboxStream)
	s4 := r.processNew(t, arm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s4)
	r.restore(t, native.MailboxStream, snap, "walk-mailboxes", "walk-restore")
	_, bw := r.owner(t, 1, holderB)
	rec, err := bw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	state := arm.State()
	state.Applied = rec.After
	rebuilt := r.arm(t, bw, rec.Chain, state)
	if err := bw.Rebuild(testnats.Context(t), rec, rebuilt); err != nil {
		t.Fatal(err)
	}
	for _, src := range []protocol.Source{s1, s2, s3} {
		r.copyIn(t, mailbox, src.StreamID, src.Seq)
	}
	if !slices.Contains(rebuilt.decided, s1.Seq) || !slices.Contains(rebuilt.decided, s2.Seq) {
		t.Fatalf("rebuild decided %v, want both out-of-order sources %d and %d", rebuilt.decided, s1.Seq, s2.Seq)
	}
	secondSnapshot := r.snapshot(t, native.MailboxStream)
	r.restore(t, native.MailboxStream, secondSnapshot, "walk-mailboxes-again", "walk-restore-again")
	_, cw := r.owner(t, 2, "replica-c")
	r.recoverAndRebuild(t, cw, rebuilt.State())
	for _, src := range []protocol.Source{s1, s2, s3} {
		r.copyIn(t, mailbox, src.StreamID, src.Seq)
	}
}

func commitRecoveryPoint(t *testing.T, r *restoreRig, owner *store.Owner, cw *store.CopyWriter, seq uint64) {
	t.Helper()
	mailboxes, covered := cw.NewestWrite()
	checkpoint := listenerwire.FanoutCheckpoint{
		SourceStreamID: r.streamID(t, bus.Stream), SourceSeq: seq, MailboxStreamID: mailboxes,
		CoveredCopySeq: &covered,
	}
	if err := owner.Advance(testnats.Context(t), checkpoint, nil); err != nil {
		t.Fatal(err)
	}
	if err := owner.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func recoveryAddedContexts(record slog.Record) ([]store.ContextReplay, bool) {
	var added []store.ContextReplay
	found := false
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "added_contexts" {
			added, found = attr.Value.Any().([]store.ContextReplay)
		}
		return true
	})
	return added, found
}
