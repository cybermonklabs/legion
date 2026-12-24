//go:build natslive

package store_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An owner that lags behind ENVOY_NOTIFICATIONS' tail when a restore comes copies every source up
// to the tail before rebuild_complete. Context c1 follows a topic; owner A copies s1 and
// checkpoints it; ENVOY_MAILBOXES is snapshotted; s2 and s3 are stored, and A has not decided them
// when the stream is restored from the snapshot under a new identity. Owner B recovers: its
// rebuild ends at the stream's tail, at or past s3, so c1's mailbox holds the stream_replaced
// marker, the copies of s2 and s3, and only then rebuild_complete.
func TestALaggingOwnersRebuildRunsToTheStreamsTailBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	s3 := r.publish(t, restoreTopic, bus.Stream)
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if rec.Through < s3 {
		t.Fatalf("the rebuild ends at %d, want at or past the stream's tail when the restore came, %d", rec.Through, s3)
	}
	notifications := r.streamID(t, bus.Stream)
	r.requireLog(t, mailboxOf(t, sid(0), c1),
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced,
		copyAt(notifications, s2), copyAt(notifications, s3),
		native.MarkerRebuildComplete)
}

// A registration committed under ENVOY_MAILBOXES' old identity above the partition's checkpoint,
// before the restore, gets its registration marker before rebuild_complete. Context c1 follows a
// topic; owner A copies s1 and checkpoints it; ENVOY_MAILBOXES is snapshotted; context c2's
// registration is stored and A stores its marker, which no checkpoint covers; the stream is
// restored from the snapshot, which lacks the marker. Owner B recovers from the checkpoint: its
// rebuild decides the registration again, so c2's mailbox holds its registration marker and then
// rebuild_complete, and c1's holds rebuild_complete after its stream_replaced marker.
func TestARegistrationAboveTheCheckpointGetsItsMarkerBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	atCheckpoint := aArm.State()
	snap := r.snapshot(t, native.MailboxStream)
	r.register(t, aArm, c2, restoreTopic)
	if got := r.mailboxLog(t, mailboxOf(t, sid(0), c2)); !slices.Equal(got, []string{native.MarkerRegistration}) {
		t.Fatalf("before the restore c2's mailbox holds %q, want its registration marker", got)
	}
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	_, bw := r.owner(t, 1, holderB)
	r.recoverAndRebuild(t, bw, atCheckpoint)
	notifications := r.streamID(t, bus.Stream)
	r.requireLog(t, mailboxOf(t, sid(0), c1),
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, native.MarkerRebuildComplete)
	r.requireLog(t, mailboxOf(t, sid(0), c2), native.MarkerRegistration, native.MarkerRebuildComplete)
}

// A context first registered after a restore, above the checkpoint and at or below the rebuild's
// boundary, gets rebuild_complete. Context c1 follows a topic; owner A copies s1 and checkpoints
// it; ENVOY_MAILBOXES is restored under a new identity; then context c2's registration is stored.
// Owner B recovers: its boundary is the stream's tail, at or past c2's registration, so c2's
// mailbox holds its registration marker and then rebuild_complete.
func TestAContextFirstRegisteredAfterARestoreGetsRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")
	src := r.contextRecord(t, sid(0), c2, registrationOf(restoreTopic))
	r.records[src.Seq] = *src.Context

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if rec.Through < src.Seq {
		t.Fatalf("the rebuild ends at %d, below c2's registration at %d", rec.Through, src.Seq)
	}
	r.requireLog(t, mailboxOf(t, sid(0), c2), native.MarkerRegistration, native.MarkerRebuildComplete)
}

// A second restore before the partition passes the first one's boundary replaces the open rebuild,
// and the first restore's rebuild_complete is never written. Context c1 follows a topic; owner A
// copies s1 and checkpoints it; ENVOY_MAILBOXES is restored under a new identity (restore 1);
// owner B recovers, stores its open rebuild in the checkpoint as its arm does and stores its gap
// marker, and stops before its boundary; ENVOY_MAILBOXES is restored again (restore 2). Owner C
// recovers: its open rebuild names restore 2 alone, and c1's mailbox ends holding restore 2's
// rebuild_complete and no rebuild_complete of restore 1.
func TestASecondRestoreBeforeTheBoundaryReplacesTheOpenRebuild(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	const first, second = "restore-mailboxes-1", "restore-mailboxes-2"
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored-1", first)

	_, bw := r.owner(t, 1, holderB)
	ctx := testnats.Context(t)
	rec, err := bw.Recover(ctx)
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	if open := rec.OpenRebuild(); open == nil || !slices.Equal(open.RecoveryIDs, []string{first}) {
		t.Fatalf("B's open rebuild is %+v, want one that owes restore 1's rebuild_complete", open)
	}
	storeOpenRebuild(t, bw, rec)
	state := aArm.State().Clone()
	state.Applied = rec.After
	if _, err := bw.StartRebuild(ctx, rec, r.arm(t, bw, rec.Chain, state)); err != nil {
		t.Fatalf("B's rebuild start: %v", err)
	}
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored-2", second)

	_, cw := r.owner(t, 2, holderC)
	rec, _ = r.recoverAndRebuild(t, cw, aArm.State())
	if open := rec.OpenRebuild(); open == nil || !slices.Equal(open.RecoveryIDs, []string{second}) {
		t.Fatalf("C's open rebuild is %+v, want one that owes restore 2's rebuild_complete alone", open)
	}
	requireRebuildCompletes(t, r, mailbox, second)
}

// A later restore replaces an open rebuild the partition keeps past its boundary, as a held
// session's position keeps it, and the first restore's rebuild_complete is never owed again.
// Context c1 follows a topic; owner A copies s1 and checkpoints it; ENVOY_MAILBOXES is restored
// under a new identity (restore 1), and snapshotted again before any marker of the rebuild; owner B
// recovers and rebuilds, storing restore 1's rebuild_complete, copies s2, and commits a checkpoint
// past the boundary that still holds the open rebuild. ENVOY_MAILBOXES is restored from the second
// snapshot (restore 2), which lacks restore 1's rebuild_complete. Owner C recovers: its open
// rebuild names restore 2 alone, and c1's mailbox holds restore 2's rebuild_complete and none of
// restore 1's.
func TestALaterRestoreReplacesAnOpenRebuildKeptPastItsBoundary(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	const first, second = "restore-mailboxes-1", "restore-mailboxes-2"
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored-1", first)
	beforeRebuild := r.snapshot(t, native.MailboxStream)

	b, bw := r.owner(t, 1, holderB)
	ctx := testnats.Context(t)
	rec, err := bw.Recover(ctx)
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	storeOpenRebuild(t, bw, rec)
	state := aArm.State().Clone()
	state.Applied = rec.After
	bArm := r.arm(t, bw, rec.Chain, state)
	if err := bw.Rebuild(ctx, rec, bArm); err != nil {
		t.Fatalf("B's rebuild: %v", err)
	}
	requireRebuildCompletes(t, r, mailbox, first)
	s2 := r.processNew(t, bArm, restoreTopic)
	kept := r.checkpointAt(t, s2)
	kept.OpenRebuild = rec.OpenRebuild()
	if kept.OpenRebuild == nil || kept.OpenRebuild.Through == nil || *kept.OpenRebuild.Through >= s2 {
		t.Fatalf("B's open rebuild is %+v, want one whose boundary lies below s2, at %d", kept.OpenRebuild, s2)
	}
	if err := b.Advance(ctx, kept, nil); err != nil {
		t.Fatalf("B's progress past its boundary, keeping its open rebuild: %v", err)
	}
	if err := b.Checkpoint(ctx); err != nil {
		t.Fatalf("B's commit past its boundary, keeping its open rebuild: %v", err)
	}
	r.restore(t, native.MailboxStream, beforeRebuild, "mailboxes-restored-2", second)

	_, cw := r.owner(t, 2, holderC)
	rec, _ = r.recoverAndRebuild(t, cw, bArm.State())
	if open := rec.OpenRebuild(); open == nil || !slices.Equal(open.RecoveryIDs, []string{second}) {
		t.Fatalf("C's open rebuild is %+v, want one that owes restore 2's rebuild_complete alone", open)
	}
	requireRebuildCompletes(t, r, mailbox, second)
}

func storeOpenRebuild(t *testing.T, cw *store.CopyWriter, rec *store.Recovery) {
	t.Helper()
	checkpoint := *rec.Checkpoint
	checkpoint.OpenRebuild = rec.OpenRebuild()
	if err := cw.StoreOpenRebuild(testnats.Context(t), checkpoint); err != nil {
		t.Fatalf("store the open rebuild in the checkpoint: %v", err)
	}
}

func requireRebuildCompletes(t *testing.T, r *restoreRig, mailbox string, recoveryIDs ...string) {
	t.Helper()
	completes := 0
	for _, entry := range r.mailboxLog(t, mailbox) {
		if entry == native.MarkerRebuildComplete {
			completes++
		}
	}
	if completes != len(recoveryIDs) {
		t.Fatalf("%s holds %d rebuild_complete markers, want one of each of %q", mailbox, completes, recoveryIDs)
	}
	for _, id := range recoveryIDs {
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.MarkerRebuildComplete, RecoveryID: id})
	}
}
