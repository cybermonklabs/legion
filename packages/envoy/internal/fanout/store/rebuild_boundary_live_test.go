//go:build natslive

package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An activation commits at least once each checkpoint interval, and keeps its checkpoint at the
// sources its rebuild has decided, while its restore boundary waits for the bucket's values to land,
// on the scan arm and on the read-once arm alike. Partition 1's owner registers context c1, copies
// s1, checkpoints it and stops; the bucket's source is stalled and c1 follows another topic, whose
// value waits in the bucket; ENVOY_MAILBOXES is restored under a new identity. Owner A activates on
// a fake clock: for each of four seconds a source of c1's topic is stored and the clock moves one
// second, and each second the checkpoint names that second's source. Once the source lands the
// follow again, the activation ends with c1's mailbox holding every copy before rebuild_complete.
func TestAnActivationCommitsEachSecondWhileItsBoundaryWaits(t *testing.T) {
	for _, row := range []struct {
		name     string
		activate func(ctx context.Context, conn *nats.Conn, cfg scan.Config) (func(), error)
	}{
		{"the scan arm", func(ctx context.Context, conn *nats.Conn, cfg scan.Config) (func(), error) {
			p, err := scan.ActivateRouted(ctx, conn, cfg, 1)
			if err != nil {
				return nil, err
			}
			return p.Close, nil
		}},
		{"the read-once arm", func(ctx context.Context, conn *nats.Conn, cfg scan.Config) (func(), error) {
			o, err := router.ActivateOwner(ctx, conn, router.Config{Config: cfg}, 1)
			if err != nil {
				return nil, err
			}
			return o.Close, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			o := confirmingOwnerIn(t, r.world)
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			s1 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s1)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit through s1: %v", err)
			}
			o.owner.Close()
			before := r.lastSeq(t, store.ContextRecordsStream)
			o.heads.DetachEpoch()
			followed := make(chan uint64, 1)
			go func() { followed <- o.c.Follow("notifications.team.beta") }()
			testwait.Until(t, "c1's follow to wait in the bucket", func() (uint64, bool) {
				last := r.lastSeq(t, store.ContextRecordsStream)
				return last, last > before
			})
			r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")

			fake := clocktest.New(time.Now())
			conn, proxy := r.rig.ConnectFanout(t, 0)
			cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
			cfg.Clock = fake
			type activation struct {
				stop func()
				err  error
			}
			activated := make(chan activation, 1)
			go func() {
				stop, err := row.activate(ctx, conn, cfg)
				activated <- activation{stop, err}
			}()
			testwait.Until(t, "A's open rebuild in the checkpoint", func() (*listenerwire.FanoutOpenRebuild, bool) {
				checkpoint, ok := r.checkpoint(t, 1)
				return checkpoint.OpenRebuild, ok && checkpoint.OpenRebuild != nil
			})
			notifications := r.streamID(t, bus.Stream)
			var sources []uint64
			for second := range 4 {
				src := r.publish(t, restoreTopic, bus.Stream)
				sources = append(sources, src)
				fake.Advance(time.Second)
				testwait.Until(t, fmt.Sprintf("a commit in second %d through the source at %d", second+1, src), func() (uint64, bool) {
					checkpoint, ok := r.checkpoint(t, 1)
					return checkpoint.SourceSeq, ok && checkpoint.SourceStreamID == notifications && checkpoint.SourceSeq >= src
				})
			}
			o.heads.AttachNextEpoch()
			<-followed
			done := testwait.Until(t, "the activation to end once the follow has landed", func() (activation, bool) {
				fake.Advance(time.Second)
				select {
				case a := <-activated:
					return a, true
				default:
					return activation{}, false
				}
			})
			if done.err != nil {
				t.Fatalf("A's activation: %v", done.err)
			}
			t.Cleanup(done.stop)
			want := []string{native.MarkerRegistration, copyAt(notifications, s1), "gap " + native.GapKindStreamReplaced}
			for _, src := range sources {
				want = append(want, copyAt(notifications, src))
			}
			r.requireLog(t, mailboxOf(t, o.c.SID, o.c.Ctx), append(want, native.MarkerRebuildComplete)...)
		})
	}
}

// A registration record that a restore of ENVOY_NOTIFICATIONS lost and that lands again gets its
// registration marker at its new position, before rebuild_complete. Partition 1's owner holds
// context c1, copies s1 and checkpoints it; ENVOY_NOTIFICATIONS is snapshotted; context c2 of the
// same session registers and the owner stores its marker; the bucket's source is stalled and the
// stream is restored from the snapshot, which lacks c2's records, and the next epoch's source lands
// them again. Owner A activates: c2's mailbox holds its first marker, the stream_replaced marker,
// the marker at the position the record landed again at, and then rebuild_complete.
func TestALostRegistrationThatLandsAgainGetsItsMarkerBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	o := confirmingOwnerIn(t, r.world)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	snap := r.snapshot(t, bus.Stream)
	c2 := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	o.decideThrough(t, c2.Register(restoreTopic))
	o.owner.Close()
	o.heads.DetachEpoch()
	r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications-1")
	o.heads.AttachNextEpoch()
	again := c2.Landed()

	conn, proxy := r.rig.ConnectFanout(t, 0)
	p, err := scan.ActivateRouted(ctx, conn, routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("activate partition 1 after the restore: %v", err)
	}
	t.Cleanup(p.Close)
	if p.Seen() < again {
		t.Fatalf("the rebuild took the sources through %d, below c2's record landed again at %d", p.Seen(), again)
	}
	r.requireLog(t, mailboxOf(t, c2.SID, c2.Ctx),
		native.MarkerRegistration, "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, native.MarkerRebuildComplete)
}

// The next owner of a partition whose rebuild has not passed its boundary keeps the boundary and
// the owed markers the checkpoint stores, on the same replica or on another. Partition 1's owner
// copies s1 and checkpoints it; ENVOY_MAILBOXES is snapshotted; the owner copies s2 and stops;
// the stream is restored from the snapshot. Owner A activates, reads its boundary while it rebuilds
// and commits it with its open rebuild, and stops before the boundary; then source n is stored.
// The partition's next owner, A again after a restart or B after a takeover, rebuilds to the stored
// boundary: the mailbox holds the stream_replaced marker and the copy of s2 once each, then
// rebuild_complete once, and n's copy only after it.
func TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers(t *testing.T) {
	for _, row := range []struct {
		name   string
		holder string
		member int
	}{{"a restart", holderA, 0}, {"a takeover", holderB, 1}} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			o := confirmingOwnerIn(t, r.world)
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
			s1 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s1)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit through s1: %v", err)
			}
			snap := r.snapshot(t, native.MailboxStream)
			s2 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s2)
			o.owner.Close()
			r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

			first, stop := activateStepwise(t, r, holderA, 0)
			testwait.Until(t, "A's open rebuild to name its boundary in the checkpoint", func() (*listenerwire.FanoutOpenRebuild, bool) {
				done, err := first.RebuildStep(ctx)
				if err != nil && !errors.Is(err, store.ErrUndecided) {
					t.Fatalf("a step of A's rebuild: %v", err)
				}
				if done {
					t.Fatal("A passed its boundary before it committed the boundary")
				}
				if err := first.CommitStep(ctx); err != nil {
					t.Fatalf("A's commit during its rebuild: %v", err)
				}
				checkpoint, ok := r.checkpoint(t, 1)
				return checkpoint.OpenRebuild, ok && checkpoint.OpenRebuild != nil && checkpoint.OpenRebuild.Through != nil
			})
			n := r.publish(t, restoreTopic, bus.Stream)
			stop()

			conn, proxy := r.rig.ConnectFanout(t, row.member)
			next, err := scan.ActivateRouted(ctx, conn, routedConfig(row.holder, r.rig.KeepPinned(t, proxy.URL())), 1)
			if err != nil {
				t.Fatalf("activate partition 1 as %s after A stopped before its boundary: %v", row.holder, err)
			}
			t.Cleanup(next.Close)
			if next.Seen() >= n {
				t.Fatalf("the next owner's rebuild took the sources through %d, past n, at %d, stored after the boundary's read", next.Seen(), n)
			}
			offerFrom(t, r, next, n)
			notifications := r.streamID(t, bus.Stream)
			r.requireLog(t, mailbox,
				native.MarkerRegistration, copyAt(notifications, s1),
				"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2),
				native.MarkerRebuildComplete, copyAt(notifications, n))
		})
	}
}

// The restore boundary waits until every value envoy_context_records held at the rebuild's start
// has landed in ENVOY_NOTIFICATIONS, and the wait holds no copy and no gap marker. Partition 1's
// owner holds contexts c1 and c2 of one session, registered, copies s1 and checkpoints it, and
// stops. The bucket's source is stalled, and c2 registers again: its commit waits in the bucket.
// ENVOY_MAILBOXES is snapshotted, s2 is stored, and the stream is restored from the snapshot. Owner
// A activates and rebuilds: while the source is stalled it stores the stream_replaced marker and
// copies s2, and passes no boundary. Once the source lands the commit again, A reads its boundary
// and decides c2's new registration before rebuild_complete.
func TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile(t *testing.T) {
	r := startRestoreRig(t)
	o := confirmingOwnerIn(t, r.world)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	c2 := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	o.decideThrough(t, c2.Register(restoreTopic))
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	o.owner.Close()
	before := r.lastSeq(t, store.ContextRecordsStream)
	o.heads.DetachEpoch()
	registered := make(chan uint64, 1)
	go func() { registered <- c2.Register(restoreTopic) }()
	testwait.Until(t, "c2's new registration to wait in the bucket", func() (uint64, bool) {
		last := r.lastSeq(t, store.ContextRecordsStream)
		return last, last > before
	})
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	p, _ := activateStepwise(t, r, holderA, 0)
	testwait.Until(t, "A's rebuild to reach the stream's tail and wait for its boundary", func() (error, bool) {
		done, err := p.RebuildStep(ctx)
		if done {
			t.Fatal("A passed its boundary while c2's new registration had not landed")
		}
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild: %v", err)
		}
		return err, err != nil
	})
	notifications := r.streamID(t, bus.Stream)
	c1Mailbox, c2Mailbox := mailboxOf(t, o.c.SID, o.c.Ctx), mailboxOf(t, c2.SID, c2.Ctx)
	r.requireLog(t, c1Mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2))
	o.heads.AttachNextEpoch()
	<-registered
	testwait.Until(t, "A's rebuild to pass its boundary", func() (bool, bool) {
		done, err := p.RebuildStep(ctx)
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild: %v", err)
		}
		return done, done
	})
	offerFrom(t, r, p, p.Seen()+1)
	r.requireLog(t, c1Mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2), native.MarkerRebuildComplete)
	r.requireLog(t, c2Mailbox,
		native.MarkerRegistration, "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, native.MarkerRebuildComplete)
}

func activateStepwise(t *testing.T, r *restoreRig, holder string, member int) (*scan.Partition, func()) {
	t.Helper()
	ctx := testnats.Context(t)
	conn, proxy := r.rig.ConnectFanout(t, member)
	a, err := scan.ContendRouted(ctx, conn, routedConfig(holder, r.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("contend for partition 1 as %s: %v", holder, err)
	}
	stop := sync.OnceFunc(a.Close)
	t.Cleanup(stop)
	for _, step := range []func(context.Context) error{a.TakeOwnerKey, a.InstallCopyFence, a.InstallMailboxFence, a.InstallControlFence} {
		if err := step(ctx); err != nil {
			t.Fatalf("an acquisition step of partition 1 as %s: %v", holder, err)
		}
	}
	p, err := a.Activate(ctx)
	if err != nil {
		t.Fatalf("activate partition 1 as %s: %v", holder, err)
	}
	if err := p.Start(ctx); err != nil {
		t.Fatalf("start partition 1's owner as %s: %v", holder, err)
	}
	return p, stop
}

func offerFrom(t *testing.T, r *restoreRig, p *scan.Partition, from uint64) {
	t.Helper()
	for _, msg := range r.messagesOn(t, bus.Stream, ">") {
		if msg.Sequence < from || msg.Sequence <= p.Seen() {
			continue
		}
		if err := p.Offer(r.storedSource(t, msg.Sequence)); err != nil {
			t.Fatalf("hand the owner the source at %d: %v", msg.Sequence, err)
		}
		if err := p.Turn(testnats.Context(t)); err != nil {
			t.Fatalf("decide the source at %d: %v", msg.Sequence, err)
		}
	}
}

func (r *restoreRig) lastSeq(t *testing.T, stream string) uint64 {
	t.Helper()
	status, err := r.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s at its leader: %v", stream, err)
	}
	return status.LastSequence
}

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
