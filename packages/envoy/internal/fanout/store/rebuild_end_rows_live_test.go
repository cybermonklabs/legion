//go:build natslive

package store_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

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

// (e) The end-phase marker names the registration in force at the restore boundary, with no hold,
// when its context retires and registers again above the boundary while the rebuild is still
// below it; the later registration's marker comes at its own place, after rebuild_complete.
// Partition 1's owner registers context c (R1), copies s1 and checkpoints it; ENVOY_MAILBOXES is
// snapshotted; the owner copies s2 and stops; the stream is restored from the snapshot. Owner A
// activates and commits its boundary while it rebuilds, stopping before it; c retires and
// registers again (R2); A passes its boundary, then decides the retirement and R2.
func TestARegistrationReplacedAboveTheBoundaryKeepsItsEndPhaseMarker(t *testing.T) {
	r := startRestoreRig(t)
	fake := fixturePointClock(t)
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock = fake
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	point := awaitFixturePoint(t, r, fake, s1, r.lastOn(t, native.MailboxStream, mailbox))
	r1, ok := o.state()
	if !ok || r1.CutStreamID == "" {
		t.Fatalf("the owner holds no resolved registration of c: %+v", r1)
	}
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s2)
	o.owner.Close()
	const recovery = "restore-mailboxes-1"
	link := r.restore(t, native.MailboxStream, snap, "mailboxes-restored", recovery)
	notifications := r.streamID(t, bus.Stream)

	var logs logtest.Recorder
	a := activateEndRows(t, r, holderA, 0, slog.New(&logs))
	point.requireSelected(t, &logs, protocol.Position{StreamID: notifications, Seq: s1}, link.RestoredThrough)
	// The boundary read beside the steps waits for A's own sync record to land, so the steps can
	// reach the stream's tail first and end the rebuild in the step that takes the boundary. Read
	// first, the boundary leaves steps to take after a commit.
	if err := a.AwaitRebuildBoundary(ctx); err != nil {
		t.Fatalf("A's boundary read: %v", err)
	}
	open := testwait.Until(t, "A's open rebuild to name its boundary in the checkpoint", func() (*listenerwire.FanoutOpenRebuild, bool) {
		done, err := a.RebuildStep(ctx)
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild: %v", err)
		}
		if done {
			t.Fatal("A passed its boundary before it committed the boundary")
		}
		if err := a.CommitStep(ctx); err != nil {
			t.Fatalf("A's commit during its rebuild: %v", err)
		}
		checkpoint, ok := r.checkpoint(t, 1)
		return checkpoint.OpenRebuild, ok && checkpoint.OpenRebuild != nil && checkpoint.OpenRebuild.Through != nil
	})
	r.requireBoundaryPastSync(t, "A", *open.Through)
	retired := o.c.Retire()
	again := o.c.Register(restoreTopic)
	testwait.Until(t, "A's rebuild to pass its boundary", func() (bool, bool) {
		done, err := a.RebuildStep(ctx)
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild: %v", err)
		}
		return done, done
	})
	if a.Seen() >= retired {
		t.Fatalf("A's rebuild took the sources through %d, past the retirement at %d stored after its boundary's read", a.Seen(), retired)
	}
	offerFrom(t, r, a, retired)
	if a.Seen() < again {
		t.Fatalf("A took the sources through %d, below R2 at %d", a.Seen(), again)
	}
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2),
		native.MarkerRegistration, native.MarkerRebuildComplete, native.MarkerRegistration)
	r.requireMarkerID(t, mailbox, native.FanoutMarker{
		Kind: native.MarkerRegistration, SourceStreamID: r1.CutStreamID, SourceSeq: r1.Cut,
		RegistrationOrigin: r1.RegistrationOrigin, RegistrationRevision: r1.RegistrationRevision,
		NotificationsStreamID: notifications,
		RebuildPlace:          native.RebuildPlaceEnd, RebuildRecoveryIDs: []string{recovery},
	})
}

// A resolved registration whose stored state cannot give its marker holds only its session.
// The mailbox snapshot requires file storage. The fault survives an owner restart and a takeover;
// free sessions continue, and a later head that restores the registration fields releases the
// held end phase before any copy above its boundary.
func TestAMissingStoredRegistrationMarkerHoldsOnlyItsSessionAcrossRestartAndTakeover(t *testing.T) {
	r := startRestoreRig(t)
	o := confirmingOwnerIn(t, r.world)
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
		t.Fatal("no second session belongs to partition 1")
	}
	freeContext := o.heads.Context(free, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	freeContext.Register(restoreTopic)
	offerFrom(t, r, o.owner, o.owner.Seen()+1)
	first := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	key := store.ContextPrefix(1) + o.c.SID + "." + o.c.Ctx
	raw, _, ok := r.stateAt(t, key)
	if !ok {
		t.Fatal("the registered context has no stored value")
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](raw)
	if err != nil {
		t.Fatal(err)
	}
	value.CutStreamID, value.RegistrationOrigin, value.RegistrationRevision = "", "", nil
	fault, err := listenerwire.EncodeFanout(value)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := r.snapshot(t, native.MailboxStream)
	o.owner.Close()
	planter, _, _ := r.acquire(t, 1, config(1, holderB))
	checkpoint, ok := r.checkpoint(t, 1)
	if !ok {
		t.Fatal("the partition has no checkpoint")
	}
	if err := planter.Advance(ctx, checkpoint, map[string][]byte{key: fault}); err != nil {
		t.Fatal(err)
	}
	if err := planter.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	const recovery = "restore-fault-mailboxes-1"
	r.restore(t, native.MailboxStream, snapshot, "fault-mailboxes-restored", recovery)
	notifications := r.streamID(t, bus.Stream)
	mailbox, freeMailbox := mailboxOf(t, o.c.SID, o.c.Ctx), mailboxOf(t, free, freeContext.Ctx)
	var logs logtest.Recorder
	owner := activateEndRows(t, r, holderC, 2, slog.New(&logs))
	finishEndRebuild(t, owner)
	if !owner.HeldSession(o.c.SID) {
		t.Fatal("the context whose stored state cannot give its marker is not held")
	}
	if err := owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, first), "gap "+native.GapKindStreamReplaced)
	r.requireLog(t, freeMailbox,
		native.MarkerRegistration, copyAt(notifications, first), "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, native.MarkerRebuildComplete)
	named := false
	for _, record := range logs.Records() {
		if record.Level < slog.LevelError {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			named = named || attr.Key == "context" && attr.Value.String() == o.c.Ctx
			return true
		})
	}
	if !named {
		t.Fatal("no error names the context whose registration marker is missing")
	}
	held := endRowValue(t, r, key)
	for _, next := range []struct {
		holder string
		member int
	}{{holderC, 2}, {holderA, 0}} {
		owner.Close()
		owner = activateEndRows(t, r, next.holder, next.member, slog.New(&logs))
		if err := owner.FinishRebuild(ctx); err != nil {
			t.Fatal(err)
		}
		if !owner.HeldSession(o.c.SID) {
			t.Fatalf("the session lost its hold after activation as %s on member %d", next.holder, next.member)
		}
		source := r.publish(t, restoreTopic, bus.Stream)
		offerFrom(t, r, owner, source)
		if err := owner.CommitStep(ctx); err != nil {
			t.Fatal(err)
		}
		if owner.Settled() < source {
			t.Fatalf("the free session made no progress past source %d", source)
		}
		if got := endRowValue(t, r, key); got.HoldSeq == nil || held.HoldSeq == nil ||
			*got.HoldSeq != *held.HoldSeq || got.HoldStreamID != held.HoldStreamID ||
			!slices.Equal(got.RebuildEndRecoveryIDs, held.RebuildEndRecoveryIDs) {
			t.Fatalf("the stored hold changed from %+v to %+v across activation", held, got)
		}
	}
	boundary := *held.RebuildEndSeq
	repair := o.c.Follow()
	last := r.publish(t, restoreTopic, bus.Stream)
	offerFrom(t, r, owner, repair)
	testwait.Until(t, "the repaired context's end phase and held copies to be stored", func() ([]string, bool) {
		if err := owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		if err := owner.CommitStep(ctx); err != nil {
			t.Fatal(err)
		}
		log := r.mailboxLog(t, mailbox)
		return log, !owner.HeldSession(o.c.SID) && slices.Contains(log, native.MarkerRebuildComplete)
	})
	var afterBoundary bool
	for _, message := range r.mailboxItems(t, mailbox) {
		header := natsgo.Header(message.Header)
		if header.Get(native.HeaderMarker) == native.MarkerRebuildComplete {
			afterBoundary = true
		}
		if header.Get(native.HeaderMarker) == "" &&
			header.Get(native.HeaderSourceSeq) == native.FormatSequence(last) && last > boundary && !afterBoundary {
			t.Fatalf("a held copy above boundary %d was stored before rebuild_complete", boundary)
		}
	}
	r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.MarkerRebuildComplete, RecoveryID: recovery})
}

// A kept pair whose head record lands again above the restore boundary still receives its
// end-phase registration marker at the rebuild's end, since its pair does not change. The mailbox
// restore uses a snapshot. Partition 1's owner registers context c and copies s1 and checkpoints
// it; ENVOY_MAILBOXES is snapshotted; the owner copies s2 and stops; the stream is restored. Owner
// A commits its boundary while it rebuilds, then the context's unchanged head is written and lands
// again above it, and A passes its boundary and takes that record.
func TestAKeptPairWhoseHeadRecordLandsAgainAboveTheBoundaryGetsTheEndPhaseMarker(t *testing.T) {
	r := startRestoreRig(t)
	fake := fixturePointClock(t)
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock = fake
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	first := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	point := awaitFixturePoint(t, r, fake, first, r.lastOn(t, native.MailboxStream, mailboxOf(t, o.c.SID, o.c.Ctx)))
	r1, ok := o.state()
	if !ok || r1.CutStreamID == "" {
		t.Fatalf("the registered context holds no resolved registration: %+v", r1)
	}
	snapshot := r.snapshot(t, native.MailboxStream)
	second := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, second)
	o.owner.Close()
	const recovery = "restore-point3-mailboxes-1"
	link := r.restore(t, native.MailboxStream, snapshot, "point3-mailboxes-restored", recovery)
	notifications := r.streamID(t, bus.Stream)
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	var logs logtest.Recorder
	a := activateEndRows(t, r, holderA, 0, slog.New(&logs))
	point.requireSelected(t, &logs, protocol.Position{StreamID: notifications, Seq: first}, link.RestoredThrough)
	// As in TestARegistrationReplacedAboveTheBoundaryKeepsItsEndPhaseMarker, the boundary is read
	// before the steps, which can otherwise reach the tail while the read waits for A's sync record.
	if err := a.AwaitRebuildBoundary(ctx); err != nil {
		t.Fatal(err)
	}
	open := testwait.Until(t, "A's open rebuild to commit its boundary", func() (*listenerwire.FanoutOpenRebuild, bool) {
		done, err := a.RebuildStep(ctx)
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatal(err)
		}
		if done {
			t.Fatal("A passed its boundary before committing it")
		}
		if err := a.CommitStep(ctx); err != nil {
			t.Fatal(err)
		}
		checkpoint, ok := r.checkpoint(t, 1)
		return checkpoint.OpenRebuild, ok && checkpoint.OpenRebuild != nil && checkpoint.OpenRebuild.Through != nil
	})
	r.requireBoundaryPastSync(t, "A", *open.Through)
	relanded := o.c.Write(o.c.Head())
	finishEndRebuild(t, a)
	if a.Seen() >= relanded {
		t.Fatalf("A's rebuild reached %d, past the re-landed record at %d", a.Seen(), relanded)
	}
	offerFrom(t, r, a, relanded)
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, first),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, second),
		native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireMarkerID(t, mailbox, native.FanoutMarker{
		Kind: native.MarkerRegistration, SourceStreamID: r1.CutStreamID, SourceSeq: r1.Cut,
		RegistrationOrigin: r1.RegistrationOrigin, RegistrationRevision: r1.RegistrationRevision,
		NotificationsStreamID: notifications,
		RebuildPlace:          native.RebuildPlaceEnd, RebuildRecoveryIDs: []string{recovery},
	})
}

// TestAPairReturningAfterNotificationsRestoresGetsItsEndMarkerAfterTheRebuiltSiblingCopy
// restores two snapshots of ENVOY_NOTIFICATIONS so the registration's resolved pair moves away
// and returns while its sibling's copies remain in the mailbox.
func TestAPairReturningAfterNotificationsRestoresGetsItsEndMarkerAfterTheRebuiltSiblingCopy(t *testing.T) {
	returningRegistrationPair(t, false)
}

// TestThreeNotificationsRestoresWithinTheDuplicateWindowEachStoreANewEndMarker restores three
// snapshots within the mailbox duplicate window, including the source kept by the first restore.
func TestThreeNotificationsRestoresWithinTheDuplicateWindowEachStoreANewEndMarker(t *testing.T) {
	returningRegistrationPair(t, true)
}

func returningRegistrationPair(t *testing.T, firstKept bool) {
	t.Helper()
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	arm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	contextID, siblingID := ctxN(1), ctxN(2)
	mailbox, siblingMailbox := mailboxOf(t, sid(0), contextID), mailboxOf(t, sid(0), siblingID)
	r.register(t, arm, siblingID, restoreTopic)
	r.commit(t, a, aw, arm.decided[len(arm.decided)-1])
	withoutRegistration := r.snapshot(t, bus.Stream)
	registration := r.contextRecord(t, sid(0), contextID, registrationOf(restoreTopic))
	r.records[registration.Seq] = *registration.Context
	r.process(t, arm, registration.Seq)
	first := r.processNew(t, arm, restoreTopic)
	r.commit(t, a, aw, first)
	original := r.streamID(t, bus.Stream)
	withRegistration := r.snapshot(t, bus.Stream)
	originalState := arm.State()
	registered := originalState.Contexts[protocol.ContextKey{Session: sid(0), Context: contextID}]
	var recoveries []string
	if firstKept {
		const recovery = "returning-pair-kept-1"
		r.restore(t, bus.Stream, withRegistration, "returning-pair-kept", recovery)
		a, aw = r.owner(t, 1, holderB)
		_, arm = r.recoverAndRebuild(t, aw, originalState)
		r.commit(t, a, aw, arm.core.State().Applied.Seq)
		r.requireMarkerID(t, mailbox, native.FanoutMarker{
			Kind: native.MarkerRegistration, SourceStreamID: original, SourceSeq: registration.Seq,
			RegistrationOrigin: registered.RegistrationOrigin, RegistrationRevision: registered.RegistrationRevision,
			NotificationsStreamID: original,
			RebuildPlace:          native.RebuildPlaceEnd, RebuildRecoveryIDs: []string{recovery},
		})
		recoveries = append(recoveries, recovery)
	}
	const missingRecovery = "returning-pair-missing-2"
	r.restore(t, bus.Stream, withoutRegistration, "returning-pair-missing", missingRecovery)
	siblingOnly := r.publish(t, restoreTopic, bus.Stream)
	moved := r.contextRecord(t, sid(0), contextID, followOf(*registration.Context))
	moved.Context.Head.Registration.Identity.Revision = new(registration.Context.Revision)
	stream, err := native.RegistrationStream(r.streamID(t, bus.Stream))
	if err != nil {
		t.Fatal(err)
	}
	moved.Context.Resolution = &listenerwire.CatchupResolutionResult{
		Outcome: listenerwire.CatchupResolutionPair, Row: 3,
		Pair: &native.ContextRetirementPair{Stream: stream, Seq: moved.Seq},
	}
	r.records[moved.Seq] = *moved.Context
	second := r.publish(t, restoreTopic, bus.Stream)
	a, aw = r.owner(t, 2, holderC)
	_, arm = r.recoverAndRebuild(t, aw, arm.State())
	r.commit(t, a, aw, second)
	afterMove := arm.State()
	if got := afterMove.Contexts[protocol.ContextKey{Session: sid(0), Context: contextID}]; got.Cut != moved.Seq {
		t.Fatalf("the restored registration's pair is at %d, want the re-landed record at %d", got.Cut, moved.Seq)
	}
	r.requireEndMarker(t, arm, contextID, missingRecovery)
	recoveries = append(recoveries, missingRecovery)

	const returnedRecovery = "returning-pair-returned-3"
	r.restore(t, bus.Stream, withRegistration, "returning-pair-returned", returnedRecovery)
	replayed := followOf(*registration.Context)
	replayed.Head.Registration.Identity.Revision = new(registration.Context.Revision)
	originalStream, err := native.RegistrationStream(original)
	if err != nil {
		t.Fatal(err)
	}
	replayed.Resolution = &listenerwire.CatchupResolutionResult{
		Outcome: listenerwire.CatchupResolutionPair, Row: 1,
		Pair: &native.ContextRetirementPair{Stream: originalStream, Seq: registration.Seq},
	}
	returned := r.contextRecord(t, sid(0), contextID, replayed)
	r.records[returned.Seq] = replayed
	rebuiltSibling := r.publish(t, restoreTopic, bus.Stream)
	_, aw = r.owner(t, 0, holderA)
	rec, err := aw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	state := afterMove.Clone()
	state.Applied = rec.After
	arm = r.arm(t, aw, rec.Chain, state)
	if err := aw.Rebuild(testnats.Context(t), rec, arm); err != nil {
		t.Fatal(err)
	}
	restored := arm.State().Contexts[protocol.ContextKey{Session: sid(0), Context: contextID}]
	if restored.Cut != registered.Cut {
		t.Fatalf("the returning registration's pair is at %d, want its first pair at %d", restored.Cut, registered.Cut)
	}
	r.requireMarkerID(t, mailbox, native.FanoutMarker{
		Kind: native.MarkerRegistration, SourceStreamID: original, SourceSeq: registration.Seq,
		RegistrationOrigin: registered.RegistrationOrigin, RegistrationRevision: registered.RegistrationRevision,
		NotificationsStreamID: original,
		RebuildPlace:          native.RebuildPlaceEnd, RebuildRecoveryIDs: []string{returnedRecovery},
	})
	recoveries = append(recoveries, returnedRecovery)
	requireRebuildCompletes(t, r, mailbox, recoveries...)
	requireRebuildCompletes(t, r, siblingMailbox, recoveries...)
	for _, destination := range []string{mailbox, siblingMailbox} {
		log := r.mailboxLog(t, destination)
		copy := r.copyIn(t, destination, r.streamID(t, bus.Stream), rebuiltSibling)
		items := r.mailboxItems(t, destination)
		if len(items) < 3 || !slices.Equal(log[len(log)-2:], []string{native.MarkerRegistration, native.MarkerRebuildComplete}) ||
			copy.Sequence >= items[len(items)-2].Sequence {
			t.Fatalf("the returning pair's end phase in %s precedes its rebuilt copy at %d: %q", destination, copy.Sequence, log)
		}
	}
	for _, message := range r.mailboxItems(t, mailbox) {
		header := natsgo.Header(message.Header)
		if header.Get(native.HeaderMarker) == "" && header.Get(native.HeaderSourceStreamID) == "returning-pair-missing" &&
			header.Get(native.HeaderSourceSeq) == native.FormatSequence(siblingOnly) {
			t.Fatalf("the source stored before the moved pair was copied to its context: %+v", header)
		}
	}
	r.copyIn(t, siblingMailbox, "returning-pair-missing", siblingOnly)
}

// TestALaterRestoreReplacesAnAlreadyQueuedHeldEndPhase requires file storage for its mailbox
// snapshots. A missing registration marker stalls the held session's queued end phase inside its
// live drain; a second mailbox restore recovers the live owner in place, discards the stalled
// drain queue, and replaces the owed end phase so release writes only the later restore's
// rebuild_complete and end-phase marker.
func TestALaterRestoreReplacesAnAlreadyQueuedHeldEndPhase(t *testing.T) {
	r := startRestoreRig(t)
	o := confirmingOwnerIn(t, r.world)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	first := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, first)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	key := store.ContextPrefix(1) + o.c.SID + "." + o.c.Ctx
	value := endRowValue(t, r, key)
	value.CutStreamID, value.RegistrationOrigin, value.RegistrationRevision = "", "", nil
	fault, err := listenerwire.EncodeFanout(value)
	if err != nil {
		t.Fatal(err)
	}
	snapshot1 := r.snapshot(t, native.MailboxStream)
	o.owner.Close()
	planter, _, _ := r.acquire(t, 1, config(1, holderB))
	checkpoint, ok := r.checkpoint(t, 1)
	if !ok {
		t.Fatal("the partition has no checkpoint")
	}
	if err := planter.Advance(ctx, checkpoint, map[string][]byte{key: fault}); err != nil {
		t.Fatal(err)
	}
	if err := planter.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	const firstRecovery, secondRecovery = "restore-queued-end-1", "restore-queued-end-2"
	r.restore(t, native.MailboxStream, snapshot1, "queued-end-mailboxes-1", firstRecovery)
	notifications := r.streamID(t, bus.Stream)
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	var logs logtest.Recorder
	conn, proxy := r.rig.ConnectFanout(t, 2, reconnecting()...)
	cfg := routedConfig(holderC, r.rig.KeepPinned(t, proxy.URL()))
	cfg.Logger = slog.New(&logs)
	acquisition, err := scan.ContendRouted(ctx, conn, cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(acquisition.Close)
	for _, step := range []func(context.Context) error{
		acquisition.TakeOwnerKey, acquisition.InstallCopyFence, acquisition.InstallMailboxFence, acquisition.InstallControlFence,
	} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := acquisition.Activate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	finishEndRebuild(t, owner)
	between := r.publish(t, restoreTopic, bus.Stream)
	offerFrom(t, r, owner, between)
	testwait.Until(t, "the live drain to queue and stall on the first restore's end phase", func() (bool, bool) {
		if err := owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		if err := owner.CommitStep(ctx); err != nil {
			t.Fatal(err)
		}
		for _, record := range logs.Records() {
			if record.Level >= slog.LevelError && record.Message == "a held session's end phase waits: its context's state cannot give the registration marker of its registration in force at the boundary" {
				return true, true
			}
		}
		return false, false
	})
	if got := endRowValue(t, r, key); !slices.Equal(got.RebuildEndRecoveryIDs, []string{firstRecovery}) {
		t.Fatalf("the stalled context owes %q, want [%q]", got.RebuildEndRecoveryIDs, firstRecovery)
	}
	snapshot2 := r.snapshot(t, native.MailboxStream)
	holdWriterThen(t, conn, proxy, func() {
		r.restore(t, native.MailboxStream, snapshot2, "queued-end-mailboxes-2", secondRecovery)
		fanouttest.RequireRenewal(t, r.ops, 1, holderC, owner.Term())
	})
	if began, err := owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("recovery in place after the second restore: began=%t err=%v", began, err)
	}
	finishEndRebuild(t, owner)
	if err := owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := endRowValue(t, r, key); !slices.Equal(got.RebuildEndRecoveryIDs, []string{secondRecovery}) {
		t.Fatalf("after the second restore the held context owes %q, want [%q]", got.RebuildEndRecoveryIDs, secondRecovery)
	}
	repair := o.c.Follow()
	after := r.publish(t, restoreTopic, bus.Stream)
	offerFrom(t, r, owner, repair)
	testwait.Until(t, "the repaired context to release only the second restore's end phase", func() ([]string, bool) {
		if err := owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		if err := owner.CommitStep(ctx); err != nil {
			t.Fatal(err)
		}
		log := r.mailboxLog(t, mailbox)
		return log, !owner.HeldSession(o.c.SID) && slices.Contains(log, native.MarkerRebuildComplete)
	})
	requireRebuildCompletes(t, r, mailbox, secondRecovery)
	st, ok := owner.State().Contexts[protocol.ContextKey{Session: o.c.SID, Context: o.c.Ctx}]
	if !ok || st.CutStreamID == "" {
		t.Fatalf("the repaired context holds no marker fields: %+v", st)
	}
	r.requireMarkerID(t, mailbox, native.FanoutMarker{
		Kind: native.MarkerRegistration, SourceStreamID: st.CutStreamID, SourceSeq: st.Cut,
		RegistrationOrigin: st.RegistrationOrigin, RegistrationRevision: st.RegistrationRevision,
		NotificationsStreamID: notifications,
		RebuildPlace:          native.RebuildPlaceEnd, RebuildRecoveryIDs: []string{secondRecovery},
	})
	r.copyIn(t, mailbox, notifications, after)
}

func activateEndRows(t *testing.T, r *restoreRig, holder string, member int, logger *slog.Logger) *scan.Partition {
	t.Helper()
	ctx := testnats.Context(t)
	conn, proxy := r.rig.ConnectFanout(t, member)
	cfg := routedConfig(holder, r.rig.KeepPinned(t, proxy.URL()))
	cfg.Logger = logger
	acquisition, err := scan.ContendRouted(ctx, conn, cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(acquisition.Close)
	for _, step := range []func(context.Context) error{
		acquisition.TakeOwnerKey, acquisition.InstallCopyFence, acquisition.InstallMailboxFence, acquisition.InstallControlFence,
	} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := acquisition.Activate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return owner
}

func finishEndRebuild(t *testing.T, owner *scan.Partition) {
	t.Helper()
	testwait.Until(t, "the owner's rebuild to finish", func() (bool, bool) {
		done, err := owner.RebuildStep(testnats.Context(t))
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatal(err)
		}
		return done, done
	})
}

func endRowValue(t *testing.T, r *restoreRig, key string) listenerwire.FanoutContextState {
	t.Helper()
	raw, _, ok := r.stateAt(t, key)
	if !ok {
		t.Fatalf("the state key %s is absent", key)
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
