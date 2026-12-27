//go:build natslive

package store_test

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A partition's owner records no open rebuild's progress past the source its checkpoint keeps
// during a rebuild in place, mapped into the stream the rebuild reads, so the next owner holds every
// registration that the rebuild decided after that source.
// Partition 1's routed owner A, on a storage connection that reconnects, copies s1 into context
// O's mailbox. In the first two rows ENVOY_MAILBOXES is snapshotted; A copies s2 and commits it;
// context N of the same session registers on a topic O does not follow, catch-up confirms the
// registration, and s3 is stored, none of them handed to A; and the mailbox stream is restored
// from the snapshot under a new identity. In the third row A commits s1 and ENVOY_NOTIFICATIONS is
// snapshotted; A copies five later sources and commits the last, the kept source; the stream is
// restored from the snapshot under a new identity, the next epoch of the bucket's source attached,
// and N registers there, confirmed as catch-up confirms it under the new identity, at sequences
// above restored_through and at or below the kept one, followed by sources past the kept one. A
// recovers in place, keeping its source. Its rebuild settles N's registration and confirmation, and
// in the third row sources past the kept one, and a commit lands: a commit step mid-rebuild, or
// the boundary's commit before the end phase with no commit after the rebuild's end. That commit
// records no progress past the kept source mapped into the rebuild's stream: the kept source after
// the mailbox restore, and the kept source clamped by restored_through after the notifications
// restore. A stops without a drain, no head of N lands past the source A settled, and owner B
// takes the partition over: B's state holds N registered, and a later notification on N's topic
// is copied into N's mailbox once.
func TestATakeoverKeepsARegistrationTheRebuildInPlaceDecidedAboveItsKeptCheckpoint(t *testing.T) {
	const followed = "notifications.team.beta"
	for _, row := range []struct {
		name          string
		notifications bool
		ended         bool
	}{
		{name: "the owner stops after a commit step mid-rebuild"},
		{name: "the owner stops after the rebuild ends with no commit after it", ended: true},
		{name: "the owner stops after a commit step mid-rebuild of a notifications restore", notifications: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			o := confirmingOwnerIn(t, r.world, reconnecting()...)
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			s1 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s1)
			old := r.streamID(t, bus.Stream)
			var n *fanouttest.HeadContext
			var kept, above, registered, confirmed, settle uint64
			if row.notifications {
				if err := o.owner.CommitStep(ctx); err != nil {
					t.Fatalf("commit through s1: %v", err)
				}
				snap := r.snapshot(t, bus.Stream)
				for range 5 {
					kept = r.publish(t, restoreTopic, bus.Stream)
					o.decide(t, kept)
				}
				if err := o.owner.CommitStep(ctx); err != nil {
					t.Fatalf("commit through the kept source at %d: %v", kept, err)
				}
				o.heads.DetachEpoch()
				link := r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications-1")
				o.heads.AttachNextEpochAfterBucket()
				above = min(kept, link.RestoredThrough)
				n = o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
				registered = n.CommitRegistration(followed)
				stream, err := native.RegistrationStream(link.To)
				if err != nil {
					t.Fatalf("build the restored identity's registration stream: %v", err)
				}
				commit := fanouttest.SourcedRevision(t, r.messageAt(t, bus.Stream, registered).Header)
				confirmation := n.Head()
				confirmation.Registration.Identity.Revision, confirmation.Change.Identity.Revision = &commit, &commit
				confirmation.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: registered, Stream: stream}
				confirmed = n.Write(confirmation)
				if confirmed > kept {
					t.Fatalf("N's confirmation landed at %d, above the kept sequence %d; want it at or below, so only the kept checkpoint mapped through the restore lies below it", confirmed, kept)
				}
				for settle = confirmed; settle <= kept; {
					settle = r.publish(t, restoreTopic, bus.Stream)
				}
			} else {
				snap := r.snapshot(t, native.MailboxStream)
				kept = r.publish(t, restoreTopic, bus.Stream)
				o.decide(t, kept)
				if err := o.owner.CommitStep(ctx); err != nil {
					t.Fatalf("commit through s2: %v", err)
				}
				above = kept
				n = o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
				registered = n.Register(followed)
				confirmed = n.Landed()
				settle = confirmed
				r.publish(t, restoreTopic, bus.Stream)
				r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")
			}
			r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
			if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
				t.Fatalf("the owner's recovery in place after the restore: began %t, %v; want a rebuild", began, err)
			}
			if row.ended {
				for done := false; !done; {
					var err error
					if done, err = o.owner.RebuildStep(ctx); err != nil && !errors.Is(err, store.ErrUndecided) {
						t.Fatalf("a step of the rebuild in place: %v", err)
					}
				}
			} else {
				for o.owner.Settled() < settle {
					done, err := o.owner.RebuildStep(ctx)
					if err != nil && !errors.Is(err, store.ErrUndecided) {
						t.Fatalf("a step of the rebuild in place: %v", err)
					}
					if done {
						t.Fatalf("the rebuild in place ended before it settled the source at %d", settle)
					}
				}
				if err := o.owner.CommitStep(ctx); err != nil {
					t.Fatalf("a commit step during the rebuild in place: %v", err)
				}
			}
			notifications := r.streamID(t, bus.Stream)
			stored, ok := r.checkpoint(t, 1)
			open := stored.OpenRebuild
			if !ok || stored.SourceStreamID != old || stored.SourceSeq != kept || registered <= above ||
				open == nil || open.StreamID != notifications {
				t.Fatalf("before the owner stops, partition 1's checkpoint is %+v (present %t) with the open rebuild %+v; want the kept source %d under %s, at %d under %s, below N's registration at %d, with an open rebuild under %s", stored, ok, open, kept, old, above, notifications, registered, notifications)
			}
			if settled := o.owner.Settled(); settled < settle || settle <= above {
				t.Fatalf("before the owner stops, it settled through %d; want at or past %d, past the kept source mapped to %d under %s", settled, settle, above, notifications)
			}
			if open.Progress != nil && *open.Progress > above {
				t.Errorf("before the owner stops, partition 1's open rebuild records progress %d, past the kept source mapped to %d under %s, which its stored state covers; want no progress, or progress at or below %d", *open.Progress, above, notifications, above)
			}

			o.owner.Close()
			conn, proxy := r.rig.ConnectFanout(t, 1)
			b, err := scan.ActivateRouted(ctx, conn, routedConfig(holderB, r.rig.KeepPinned(t, proxy.URL())), 1)
			if err != nil {
				t.Fatalf("activate partition 1 as %s after the owner stopped: %v", holderB, err)
			}
			t.Cleanup(b.Close)
			subject, err := native.ContextSubject(n.SID, n.Ctx)
			if err != nil {
				t.Fatalf("build N's head subject: %v", err)
			}
			for _, head := range r.messagesOn(t, bus.Stream, subject) {
				if head.Sequence > settle {
					t.Fatalf("N's head subject holds a head at %d, past the source at %d that the owner settled before it stopped", head.Sequence, settle)
				}
			}
			st, held := b.State().Contexts[protocol.ContextKey{Session: n.SID, Context: n.Ctx}]
			if !held || st.Status != listenerwire.FanoutContextStatusRegistered {
				t.Errorf("the next owner's recovered state holds N's context with status %q (present %t); want it registered, since its registration at %d and confirmation at %d lie above the kept source, at %d under the identity the rebuild reads, and at or below the source at %d that the former owner settled", st.Status, held, registered, confirmed, above, settle)
			}
			late := r.publish(t, followed, bus.Stream)
			offerFrom(t, r, b, late)
			if b.Settled() < late {
				t.Fatalf("the next owner settled through %d, not the later notification at %d", b.Settled(), late)
			}
			log := r.mailboxLog(t, mailboxOf(t, n.SID, n.Ctx))
			copies := 0
			for _, line := range log {
				if line == copyAt(notifications, late) {
					copies++
				}
			}
			if copies != 1 {
				t.Errorf("N's mailbox holds %d copies of the later notification at %d on %s, which N follows; want one. It holds %q", copies, late, followed, log)
			}
		})
	}
}

// A live owner that recovers in place after its rebuild in place has ended, while its checkpoint
// still names the mailbox identity before the earlier restore, keeps the coverage that checkpoint
// records under that identity: its kept checkpoint and the recovery points it stores from it carry
// that coverage, not 0.
// Partition 1's routed owner A, on a storage connection that reconnects and a clock the test moves,
// registers context c; ENVOY_MAILBOXES is snapshotted (withoutS1) before any copy of s1; A copies
// s1, commits it and stores a recovery point at s1 in the next minute; ENVOY_MAILBOXES is
// snapshotted again (withS1), holding s1's copy, and A copies s2. The stream is restored from
// withS1 under a new identity (restore 1); A recovers in place and rebuilds to the end with no
// commit after it, so its checkpoint still names the identity before restore 1. The stream is
// snapshotted and restored from that snapshot under another identity (restore 2), and A recovers in
// place again: its kept checkpoint names the identity before restore 1 and covers s2's copy there,
// the newest write under that identity, and the recovery point A stores from it in the next minute
// carries that coverage. A rebuilds to the end with no commit after it, the stream is restored from
// withoutS1 (restore 3), and A recovers in place and rebuilds: c's mailbox holds s1's copy, which
// withoutS1 lacks, once.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARestoreBeforeTheCommitAfterARebuildInPlaceKeepsTheCheckpointsCoverage(t *testing.T) {
	r := startRestoreRig(t)
	fake := fixturePointClock(t)
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock = fake
		return cfg
	}, reconnecting()...)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	withoutS1 := r.snapshot(t, native.MailboxStream)
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("setup: commit through s1: %v", err)
	}
	notifications := r.streamID(t, bus.Stream)
	awaitFixturePoint(t, r, fake, s1, r.copyIn(t, mailbox, notifications, s1).Sequence)
	withS1 := r.snapshot(t, native.MailboxStream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s2)
	s2Copy := r.copyIn(t, mailbox, notifications, s2).Sequence
	before, ok := r.checkpoint(t, 1)
	if !ok {
		t.Fatal("setup: partition 1 holds no checkpoint before the restores")
	}
	recoverInPlace := func(name string, snap testnats.StreamSnapshot) {
		t.Helper()
		r.restore(t, native.MailboxStream, snap, "mailboxes-restored-"+name, "restore-mailboxes-"+name)
		r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
		if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
			t.Fatalf("setup: the owner's recovery in place after restore %s: began %t, %v; want a rebuild", name, began, err)
		}
	}
	requireUncommitted := func(rebuild string) {
		t.Helper()
		if got, ok := r.checkpoint(t, 1); !ok || got.MailboxStreamID != before.MailboxStreamID {
			t.Fatalf("setup: after rebuild %s ended with no commit after it, partition 1's checkpoint is %+v (present %t); want one still naming %s, the identity before restore 1", rebuild, got, ok, before.MailboxStreamID)
		}
	}

	recoverInPlace("1", withS1)
	finishEndRebuild(t, o.owner)
	requireUncommitted("1")
	recoverInPlace("2", r.snapshot(t, native.MailboxStream))
	kept, ok := r.checkpoint(t, 1)
	var keptCovered uint64
	if kept.CoveredCopySeq != nil {
		keptCovered = *kept.CoveredCopySeq
	}
	if !ok || kept.MailboxStreamID != before.MailboxStreamID || kept.CoveredCopySeq == nil || keptCovered != s2Copy {
		t.Errorf("after restore 2, partition 1's kept checkpoint (present %t) names %s and covers %d (covered copy sequence set %t); want it under %s covering s2's copy there, at %d", ok, kept.MailboxStreamID, keptCovered, kept.CoveredCopySeq != nil, before.MailboxStreamID, s2Copy)
	}

	at := fake.Now().Truncate(time.Minute).Add(time.Minute + time.Second)
	fake.Set(at)
	uncovered := strings.Split(pointKeyOf(1, before.MailboxStreamID, notifications, 0, at), ".")
	point := testwait.Until(t, "A's recovery point under the identity before restore 1 in the minute after restore 2", func() ([]string, bool) {
		for key := range r.points(t, 1) {
			if parts := strings.Split(key, "."); len(parts) == len(uncovered) && parts[2] == uncovered[2] && parts[5] == uncovered[5] {
				return parts, true
			}
		}
		return nil, false
	})
	if point[4] != strconv.FormatUint(s2Copy, 10) {
		t.Errorf("A's recovery point %s under %s in the minute after restore 2 covers %s; want s2's copy there, at %d, which its checkpoint committed", strings.Join(point, "."), before.MailboxStreamID, point[4], s2Copy)
	}

	finishEndRebuild(t, o.owner)
	requireUncommitted("2")
	recoverInPlace("3", withoutS1)
	finishEndRebuild(t, o.owner)
	r.copyIn(t, mailbox, notifications, s1)
}
