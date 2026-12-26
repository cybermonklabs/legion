//go:build natslive

package store_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type twoPartitionArm struct{ *partitionArm }

func (twoPartitionArm) Partitions() uint32 { return 2 }

func restoredSession(t *testing.T, partition uint32) string {
	t.Helper()
	for n := range 1000 {
		if sid := fmt.Sprintf("ses_restored_%d", n); native.FanoutPartition(sid, 2) == partition {
			return sid
		}
	}
	t.Fatalf("no test session of partition %d of 2", partition)
	return ""
}

// When an owner adopts a restored identity of ENVOY_NOTIFICATIONS, it stores stream_replaced in each
// context of its partition whose head key holds a record, whether or not the partition applied it.
// Partition 0 of 2 applied one registration, of context applied; the head keys of contexts of its
// session hold a registration it never applied, a follow, an unfollow, a retirement and a loss
// mark; one context of the session has authority parts and no head key, and a context of a session
// of partition 1 holds a registration. Owner A checkpoints, ENVOY_NOTIFICATIONS is restored under a
// new identity, and owner B recovers: each of the six contexts' mailboxes holds one stream_replaced
// marker naming the new identity at the first sequence the restore may have lost, and neither
// of the other two mailboxes holds one.
func TestARestoredIdentityMarksEveryContextWhoseHeadHoldsARecord(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	session, other := restoredSession(t, 0), restoredSession(t, 1)
	heads := fanouttest.ContextHeads(t, r.ops)
	contextOf := func(sid string, n int) *fanouttest.HeadContext {
		return heads.Context(sid, native.ProjectScopePerson, false, fmt.Sprintf("P%02d", n))
	}
	const beta = "notifications.team.beta"

	applied := contextOf(session, 1)
	applied.Register(restoreTopic)
	unapplied := contextOf(session, 2)
	unapplied.Register(restoreTopic)
	followed := contextOf(session, 3)
	followed.Register(restoreTopic)
	followed.Follow(beta)
	unfollowed := contextOf(session, 4)
	unfollowed.Register(restoreTopic, beta)
	unfollowed.Unfollow(beta)
	retired := contextOf(session, 5)
	retired.Register(restoreTopic)
	retired.Retire()
	marked := contextOf(session, 6)
	marked.Register(restoreTopic)
	lost := marked.Head()
	lost.Lost = listenerwire.CatchupLostKept
	marked.Write(lost)
	headless := contextOf(session, 7)
	elsewhere := contextOf(other, 8)
	elsewhere.Register(restoreTopic)

	registration := r.contextRecord(t, session, applied.Ctx, registrationOf(restoreTopic))
	r.records[registration.Seq] = *registration.Context
	r.process(t, aArm, registration.Seq)
	r.commit(t, a, aw, registration.Seq)
	snap := r.snapshot(t, bus.Stream)
	link := r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications-1")

	_, bw := r.owner(t, 1, holderB)
	rec, err := bw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatalf("read the partition's recovery: %v", err)
	}
	state := aArm.State().Clone()
	state.Applied = rec.After
	if err := bw.Rebuild(testnats.Context(t), rec, twoPartitionArm{r.arm(t, bw, rec.Chain, state)}); err != nil {
		t.Fatalf("rebuild from the recovery %+v: %v", rec, err)
	}

	gap := native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: link.To, GapFirstSeq: max(registration.Seq, link.RestoredThrough) + 1}
	for _, c := range []*fanouttest.HeadContext{applied, unapplied, followed, unfollowed, retired, marked, headless, elsewhere} {
		mailbox := mailboxOf(t, c.SID, c.Ctx)
		replaced := 0
		for _, line := range r.mailboxLog(t, mailbox) {
			if line == "gap "+native.GapKindStreamReplaced {
				replaced++
			}
		}
		want := 1
		if c == headless || c == elsewhere {
			want = 0
		}
		if replaced != want {
			t.Errorf("the mailbox of %s/%s holds %d stream_replaced markers, want %d", c.SID, c.Ctx, replaced, want)
			continue
		}
		if want == 1 {
			r.requireMarkerID(t, mailbox, gap)
		}
	}
}

// A context whose registration committed before a restore of ENVOY_NOTIFICATIONS and that the
// partition had not applied gets the restore's stream_replaced marker right after the registration
// marker the rebuild stores for it, where the delivery-promise model's lateReplacedMarker stores
// it, and a context the partition held as registered gets it at the rebuild's start. Context c1
// follows a topic, and owner A copies s1 and checkpoints it; context c2's registration commits and
// is confirmed, and A decides neither of its records; ENVOY_NOTIFICATIONS is snapshotted, and s2 is
// stored and lost with the restore, which gives the stream a new identity. Owner B recovers: c1's
// mailbox holds its registration marker, the copy of s1, the stream_replaced marker and then
// rebuild_complete; c2's holds its registration marker, the stream_replaced marker naming the new
// identity, and then rebuild_complete.
func TestAContextAppliedOnlyInTheRebuildGetsStreamReplacedAfterItsRegistrationMarker(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	c2 := fanouttest.ContextHeads(t, r.ops).Context(sid(0), native.ProjectScopePerson, false, project)
	r.records[c2.Register(restoreTopic)] = registrationOf(restoreTopic)
	snap := r.snapshot(t, bus.Stream)
	r.publish(t, restoreTopic, bus.Stream)
	old := r.streamID(t, bus.Stream)
	link := r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications-1")

	_, bw := r.owner(t, 1, holderB)
	r.recoverAndRebuild(t, bw, aArm.State())
	r.requireLog(t, mailboxOf(t, sid(0), c1),
		native.MarkerRegistration, copyAt(old, s1), "gap "+native.GapKindStreamReplaced, native.MarkerRegistration, native.MarkerRebuildComplete)
	mailbox := mailboxOf(t, c2.SID, c2.Ctx)
	r.requireLog(t, mailbox, native.MarkerRegistration, "gap "+native.GapKindStreamReplaced, native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: link.To, GapFirstSeq: max(s1, link.RestoredThrough) + 1})
}

// A repository_withheld or retention marker that names a position a restore of
// ENVOY_NOTIFICATIONS kept goes under the id of the identity that first stored that position, so a
// writer that stores it again after the restore, as a rebuild that decides the position again
// does, stores the same message. Owner A stores the marker for s1's position under the stream's
// identity; ENVOY_NOTIFICATIONS is restored from a snapshot holding s1 under a new identity; owner
// B stores the marker for s1's position under that identity: its store answers the sequence of A's
// marker, which the mailbox holds alone.
func TestAGapMarkerOfAKeptPositionKeepsItsIdAcrossARestoreOfTheSourceStream(t *testing.T) {
	for _, kind := range []string{native.GapKindRepositoryWithheld, native.GapKindRetention} {
		t.Run(kind, func(t *testing.T) {
			r := startRestoreRig(t)
			_, aw := r.owner(t, 0, holderA)
			mailbox := mailboxOf(t, sid(0), ctxN(1))
			s1 := r.publish(t, restoreTopic, bus.Stream)
			old := r.streamID(t, bus.Stream)
			first, err := aw.StoreMarker(testnats.Context(t), store.Marker{Kind: kind, Mailbox: mailbox, Gap: protocol.Position{StreamID: old, Seq: s1}})
			if err != nil {
				t.Fatalf("A's %s marker for s1 at %d: %v", kind, s1, err)
			}
			const restored = "notifications-restored"
			r.restore(t, bus.Stream, r.snapshot(t, bus.Stream), restored, "restore-notifications-1")

			_, bw := r.owner(t, 1, holderB)
			again, err := bw.StoreMarker(testnats.Context(t), store.Marker{Kind: kind, Mailbox: mailbox, Gap: protocol.Position{StreamID: restored, Seq: s1}})
			if err != nil {
				t.Fatalf("B's %s marker for s1 at %d under %s: %v", kind, s1, restored, err)
			}
			if again != first {
				t.Fatalf("B's store of the %s marker for s1 answered %d, want %d, A's marker of the position the restore kept", kind, again, first)
			}
			r.requireLog(t, mailbox, "gap "+kind)
		})
	}
}
