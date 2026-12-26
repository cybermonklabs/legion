//go:build natslive

package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestARebuildStoresTheEndPhaseMarkerOfARegistrationWhoseRecordAndMarkerAgedOut uses a snapshot
// and restore after retention, so its stores must preserve the restored mailbox contents.
func TestARebuildStoresTheEndPhaseMarkerOfARegistrationWhoseRecordAndMarkerAgedOut(t *testing.T) {
	r := &restoreRig{world: startWorldOf(t, fanouttest.Options{NotificationsAllowDeletes: true}), records: map[uint64]protocol.ContextRecord{}}
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	registration := r.contextRecord(t, sid(0), c1, registrationOf(restoreTopic))
	r.records[registration.Seq] = *registration.Context
	r.process(t, aArm, registration.Seq)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	notifications := r.streamID(t, bus.Stream)
	r.deleteMessage(t, bus.Stream, registration.Seq)
	marker := registrationMarkerSeqs(t, r, mailbox)
	if len(marker) != 1 {
		t.Fatalf("c1's mailbox holds registration markers at %v, want one", marker)
	}
	r.deleteMessage(t, native.MailboxStream, marker[0])
	const recovery = "restore-mailboxes-1"
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", recovery)

	_, bw := r.owner(t, 1, holderB)
	r.recoverAndRebuild(t, bw, aArm.State())
	r.requireLog(t, mailbox,
		copyAt(notifications, s1), "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireEndMarker(t, aArm, c1, recovery)
}

// TestARebuildStoresANewEndPhaseMarkerWhereTheRestoreKeptTheRegistrationsMarker restores a
// snapshot that keeps the original marker and its duplicate-window entry.
func TestARebuildStoresANewEndPhaseMarkerWhereTheRestoreKeptTheRegistrationsMarker(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	r.commit(t, a, aw, aArm.decided[len(aArm.decided)-1])
	const recovery = "restore-mailboxes-1"
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", recovery)

	_, bw := r.owner(t, 1, holderB)
	r.recoverAndRebuild(t, bw, aArm.State())
	r.requireLog(t, mailbox,
		native.MarkerRegistration, "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireEndMarker(t, aArm, c1, recovery)
}

// TestARestoreOfEnvoyFanoutAloneStoresItsRebuildsEndPhaseMarkerAsANewMessage restores snapshots
// of the mailbox and state stores while retaining the earlier rebuild's marker.
func TestARestoreOfEnvoyFanoutAloneStoresItsRebuildsEndPhaseMarkerAsANewMessage(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	notifications := r.streamID(t, bus.Stream)
	const first, second = "restore-mailboxes-1", "restore-state-1"
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", first)

	b, bw := r.owner(t, 1, holderB)
	_, bArm := r.recoverAndRebuild(t, bw, aArm.State())
	r.commit(t, b, bw, s1)
	snap := r.snapshot(t, stateStream)
	s2 := r.processNew(t, bArm, restoreTopic)
	r.commit(t, b, bw, s2)
	r.restore(t, stateStream, snap, "fanout-state-restored", second)

	_, cw := r.owner(t, 2, holderC)
	r.recoverAndRebuild(t, cw, bArm.State())
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1), "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, native.MarkerRebuildComplete,
		copyAt(notifications, s2),
		native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireEndMarker(t, aArm, c1, first)
	r.requireEndMarker(t, aArm, c1, second)
	requireRebuildCompletes(t, r, mailbox, first, second)
}

func (r *restoreRig) requireEndMarker(t *testing.T, arm *partitionArm, ctx string, recoveryIDs ...string) {
	t.Helper()
	st, ok := arm.State().Contexts[protocol.ContextKey{Session: sid(0), Context: ctx}]
	if !ok || st.CutStreamID == "" {
		t.Fatalf("the arm holds no registration marker of %s: %+v", ctx, st)
	}
	r.requireMarkerID(t, mailboxOf(t, sid(0), ctx), native.FanoutMarker{
		Kind: native.MarkerRegistration, SourceStreamID: st.CutStreamID, SourceSeq: st.Cut,
		RegistrationOrigin: st.RegistrationOrigin, RegistrationRevision: st.RegistrationRevision,
		NotificationsStreamID: r.streamID(t, bus.Stream),
		RebuildPlace:          native.RebuildPlaceEnd, RebuildRecoveryIDs: recoveryIDs,
	})
}

func (r *restoreRig) deleteMessage(t *testing.T, stream string, seq uint64) {
	t.Helper()
	s, err := r.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	if err := s.DeleteMsg(testnats.Context(t), seq); err != nil {
		t.Fatalf("delete %s's message at %d: %v", stream, seq, err)
	}
}
