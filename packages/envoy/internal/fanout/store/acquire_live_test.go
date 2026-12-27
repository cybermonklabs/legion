//go:build natslive

package store_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Each row of the state table "Acquisition": a partition's acquisition in its ordered steps (the
// owner key at a higher term, acquiring; the copy fence and the mailbox fence, and for partition 0
// its control fence in ENVOY_CONTROL; the owner key active with every fence sequence), crashed
// after each step, raced by a contender at each step, and an active owner's state batch, fence
// write and repair. Every row runs on its own partition of one rig, three servers in this process,
// each replica as fan-out's storage user on a connection of its own; every assertion reads the
// stream's leader.
func TestAcquisitionDecidesEachCase(t *testing.T) {
	w := startWorld(t, durable(5), durable(9))
	copyStream, mailboxStream := bus.Stream, native.MailboxStream
	copySubject := func(p uint32) string { return native.CopyFenceSubject(uint64(p)) }
	mailboxSubject := func(p uint32) string { return native.MailboxFenceSubject(uint64(p)) }

	t.Run("no owner; a contender takes the owner key at term 1 and processes nothing", func(t *testing.T) {
		const p = 1
		a, _, _ := w.contender(t, 0, config(p, holderA))
		takeKey(t, a)
		w.requireOwner(t, p, 1, holderA, listenerwire.FanoutPhaseAcquiring, nil)

		// With neither fence of its term installed, it cannot become an owner, and writes nothing.
		_, err := a.Activate(testnats.Context(t))
		requireStop(t, "activate with no fence installed", err, store.ErrActivationRefused)
		w.requireOwner(t, p, 1, holderA, listenerwire.FanoutPhaseAcquiring, nil)
		w.requireVersions(t, copyStream, copySubject(p))
		w.requireVersions(t, mailboxStream, mailboxSubject(p))
	})

	t.Run("A at step 1 crashes; B runs every step at term 2; A's later fence install is refused", func(t *testing.T) {
		const p = 2
		a, _, _ := w.contender(t, 0, config(p, holderA))
		takeKey(t, a)
		b, _, _ := w.acquire(t, 1, config(p, holderB))
		if b.Term() != 2 || b.Context().Err() != nil {
			t.Fatalf("B's owner holds term %d, stopped: %v; want term 2, active", b.Term(), b.Context().Err())
		}
		w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseActive, b)

		if err := a.InstallCopyFence(testnats.Context(t)); !errors.Is(err, store.ErrSuperseded) {
			t.Fatalf("A's late copy-fence install: %v, want it refused as superseded", err)
		}
		if err := a.InstallMailboxFence(testnats.Context(t)); !errors.Is(err, store.ErrSuperseded) {
			t.Fatalf("A's late mailbox-fence install: %v, want it refused as superseded", err)
		}
		w.requireVersions(t, copyStream, copySubject(p), 2)
		w.requireVersions(t, mailboxStream, mailboxSubject(p), 2)
	})

	t.Run("A after the copy fence crashes; B installs both at term 2; A's copies are refused", func(t *testing.T) {
		const p = 3
		a, aJS, _ := w.contender(t, 0, config(p, holderA))
		takeKey(t, a)
		if err := a.InstallCopyFence(testnats.Context(t)); err != nil {
			t.Fatalf("A's copy fence: %v", err)
		}
		w.requireVersions(t, copyStream, copySubject(p), 1)

		b, _, _ := w.acquire(t, 1, config(p, holderB))
		w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseActive, b)
		w.requireVersions(t, copyStream, copySubject(p), 1, 2)
		w.requireVersions(t, mailboxStream, mailboxSubject(p), 2)

		// A never installed a mailbox fence, so the copy it would write expects the subject to hold
		// none: B's version refuses it.
		_, err := w.copyUnder(t, aJS, p, w.source(t, p), 0)
		requireRefusedByFence(t, "A's copy under the mailbox fence it never installed", err)
	})

	t.Run("A after both fences crashes before activating; B acquires; A cannot activate", func(t *testing.T) {
		const p = 4
		a, _, _ := w.contender(t, 0, config(p, holderA))
		takeKey(t, a)
		installBoth(t, a)
		b, _, _ := w.acquire(t, 1, config(p, holderB))

		_, err := a.Activate(testnats.Context(t))
		requireStop(t, "A's activation after B acquired", err, store.ErrActivationRefused)
		w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseActive, b)
		w.requireVersions(t, copyStream, copySubject(p), 1, 2)
		// B's store replaced A's mailbox-fence version, which stays until B's first copy
		// (store.Owner.CleanUpFence).
		w.requireVersions(t, mailboxStream, mailboxSubject(p), 1, 2)
	})

	t.Run("A active at term 1; B takes the key; A's next state batch is refused and A stops pulls and acknowledgements", func(t *testing.T) {
		const p = 5
		w.createDurable(t, p)
		a, aJS, _ := w.acquire(t, 0, config(p, holderA))
		created, _ := w.checkpoint(t, p)
		sources := consumer(t, aJS, p)
		s1 := w.source(t, p)
		m1 := pull(t, sources)
		if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s1), nil); err != nil {
			t.Fatalf("A's progress through %d: %v", s1, err)
		}
		if err := a.Hold(sequence(t, m1), ackOf(t, m1)); err != nil {
			t.Fatalf("hold the source at %d: %v", s1, err)
		}
		// A pull A makes under its own context, outstanding when it stops.
		pulled := make(chan error, 1)
		go func() {
			_, err := sources.Next(jetstream.FetchContext(a.Context()))
			pulled <- err
		}()

		b, _, _ := w.contender(t, 1, config(p, holderB))
		takeKey(t, b)

		stop := requireStop(t, "A's state batch after B took the key", a.Checkpoint(testnats.Context(t)), store.ErrStateWriteRefused)
		if stop.Partition != p || stop.Term != 1 {
			t.Fatalf("A's stop names partition %d at term %d, want %d at 1", stop.Partition, stop.Term, p)
		}
		if cause := context.Cause(a.Context()); !errors.Is(cause, store.ErrStateWriteRefused) {
			t.Fatalf("A's context ended with %v, want its stop", cause)
		}
		if err := testwait.Receive(t, "A's outstanding pull to end with its stop", pulled); !errors.Is(err, context.Canceled) {
			t.Fatalf("A's outstanding pull ended with %v, want its context's end", err)
		}
		requireStop(t, "A's hold of a source after its stop", a.Hold(s1, store.Delivery{Ack: func() error {
			t.Errorf("A acknowledged a source after its stop")
			return nil
		}}), store.ErrStateWriteRefused)
		requireStop(t, "A's progress after its stop", a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s1), nil), store.ErrStateWriteRefused)

		if checkpoint, _ := w.checkpoint(t, p); !reflect.DeepEqual(checkpoint, created) {
			t.Fatalf("the refused batch stored the checkpoint %+v, want the one the owner key's creation stored, %+v", checkpoint, created)
		}
		if floor, pending := w.acked(t, p); floor != 0 || pending != 1 {
			t.Fatalf("the durable's acknowledgement floor is %d with %d pending, want 0 with the source at %d pending", floor, pending, s1)
		}
	})

	t.Run("A active, B at step 2; A's copy lands until B's mailbox fence and is repaired by its id", func(t *testing.T) {
		const p = 6
		a, aJS, _ := w.acquire(t, 0, config(p, holderA))
		s0, s1, s2 := w.source(t, p), w.source(t, p), w.source(t, p)
		if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s0), nil); err != nil {
			t.Fatalf("A's progress through %d: %v", s0, err)
		}
		if err := a.Checkpoint(testnats.Context(t)); err != nil {
			t.Fatalf("A's checkpoint at %d: %v", s0, err)
		}

		b, bJS, _ := w.contender(t, 1, config(p, holderB))
		takeKey(t, b)
		if err := b.InstallCopyFence(testnats.Context(t)); err != nil {
			t.Fatalf("B's copy fence: %v", err)
		}
		first, err := w.copyUnder(t, aJS, p, s1, a.MailboxFence().Seq)
		if err != nil || first.Duplicate {
			t.Fatalf("A's copy of %d before B's mailbox fence: %+v, %v; want it stored", s1, first, err)
		}
		if err := b.InstallMailboxFence(testnats.Context(t)); err != nil {
			t.Fatalf("B's mailbox fence: %v", err)
		}
		_, err = w.copyUnder(t, aJS, p, s2, a.MailboxFence().Seq)
		requireRefusedByFence(t, "A's copy after B's mailbox fence", err)

		// A cannot carry its checkpoint past the copy it stored, so the source stays above the
		// checkpoint B recovers, and B's copy of it under the same id is the stream's duplicate.
		if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s1, first.Sequence), nil); err != nil {
			t.Fatalf("A's progress through %d: %v", s1, err)
		}
		requireStop(t, "A's state batch after B took the key", a.Checkpoint(testnats.Context(t)), store.ErrStateWriteRefused)
		bOwner, err := b.Activate(testnats.Context(t))
		if err != nil {
			t.Fatalf("B's activation: %v", err)
		}
		if checkpoint, _ := w.checkpoint(t, p); checkpoint.SourceSeq != s0 {
			t.Fatalf("B recovers the checkpoint at %d, want A's accepted %d", checkpoint.SourceSeq, s0)
		}
		again, err := w.copyUnder(t, bJS, p, s1, bOwner.MailboxFence().Seq)
		if err != nil || !again.Duplicate || again.Sequence != first.Sequence {
			t.Fatalf("B's copy of %d: %+v, %v; want the duplicate of A's copy at %d", s1, again, err, first.Sequence)
		}
	})

	t.Run("A active, B at step 2; A's control records land until B's copy fence", func(t *testing.T) {
		const p = 7
		a, aJS, _ := w.acquire(t, 0, config(p, holderA))
		b, _, _ := w.contender(t, 1, config(p, holderB))
		takeKey(t, b)

		retirement := native.RetirementRequestSubject(p)
		authority, err := native.RepositoryAuthoritySubject("acme", "widgets")
		if err != nil {
			t.Fatalf("the authority subject: %v", err)
		}
		records := []string{retirement, authority, native.AuthorityPassSubject}
		for _, subject := range records {
			if _, err := controlUnder(t, aJS, p, subject, a.CopyFence().Seq); err != nil {
				t.Fatalf("A's record on %s before B's copy fence: %v", subject, err)
			}
		}
		if err := b.InstallCopyFence(testnats.Context(t)); err != nil {
			t.Fatalf("B's copy fence: %v", err)
		}
		for _, subject := range records {
			_, err := controlUnder(t, aJS, p, subject, a.CopyFence().Seq)
			requireRefusedByFence(t, "A's record on "+subject+" after B's copy fence", err)
		}
	})

	t.Run("B active at term 2; a late term-1 fence install by A is refused and A does not activate", func(t *testing.T) {
		const p = 8
		a, _, aProxy := w.contender(t, 0, config(p, holderA))
		takeKey(t, a)
		// A's install is in flight: its store has left A and not reached the stream when B acquires.
		held := aProxy.Withhold(copySubject(p), "")
		installed := make(chan error, 1)
		go func() { installed <- a.InstallCopyFence(testnats.Context(t)) }()
		testwait.Receive(t, "A's copy-fence store to leave A", held.Held())
		b, _, _ := w.acquire(t, 1, config(p, holderB))
		held.Release()

		if err := testwait.Receive(t, "A's copy-fence install to end", installed); !errors.Is(err, store.ErrSuperseded) {
			t.Fatalf("A's late copy-fence install: %v, want it refused as superseded", err)
		}
		if err := a.InstallMailboxFence(testnats.Context(t)); !errors.Is(err, store.ErrSuperseded) {
			t.Fatalf("A's late mailbox-fence install: %v, want it refused as superseded", err)
		}
		_, err := a.Activate(testnats.Context(t))
		requireStop(t, "A's activation", err, store.ErrActivationRefused)
		w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseActive, b)
		w.requireVersions(t, copyStream, copySubject(p), 2)
		w.requireVersions(t, mailboxStream, mailboxSubject(p), 2)
	})

	t.Run("B active; its fence write fails; B stops pulls and acknowledgements and acquires again before writing", func(t *testing.T) {
		const p = 9
		w.createDurable(t, p)
		b, bJS, _ := w.acquire(t, 0, config(p, holderB))
		created, _ := w.checkpoint(t, p)
		sources := consumer(t, bJS, p)
		s1 := w.source(t, p)
		m1 := pull(t, sources)
		if err := b.Advance(testnats.Context(t), w.checkpointAt(t, b, nil, s1), nil); err != nil {
			t.Fatalf("B's progress through %d: %v", s1, err)
		}
		if err := b.Hold(sequence(t, m1), ackOf(t, m1)); err != nil {
			t.Fatalf("hold the source at %d: %v", s1, err)
		}
		pulled := make(chan error, 1)
		go func() {
			_, err := sources.Next(jetstream.FetchContext(b.Context()))
			pulled <- err
		}()

		// ENVOY_MAILBOXES refuses every message: B's next mailbox-fence version is not stored.
		restore := w.limitMessageSize(t, mailboxStream, 16)
		requireStop(t, "B's fence refresh into a stream that refuses it", b.RefreshFences(testnats.Context(t)), store.ErrFenceWriteFailed)
		restore()
		if err := testwait.Receive(t, "B's outstanding pull to end with its stop", pulled); !errors.Is(err, context.Canceled) {
			t.Fatalf("B's outstanding pull ended with %v, want its context's end", err)
		}
		requireStop(t, "B's state batch after its stop", b.Checkpoint(testnats.Context(t)), store.ErrFenceWriteFailed)
		if checkpoint, _ := w.checkpoint(t, p); !reflect.DeepEqual(checkpoint, created) {
			t.Fatalf("the stopped owner stored the checkpoint %+v, want the one the owner key's creation stored, %+v", checkpoint, created)
		}
		if floor, pending := w.acked(t, p); floor != 0 || pending != 1 {
			t.Fatalf("the durable's acknowledgement floor is %d with %d pending, want 0 with the source at %d pending", floor, pending, s1)
		}

		again, _, _ := w.acquire(t, 1, config(p, holderB))
		if again.Term() != 2 {
			t.Fatalf("B acquires again at term %d, want 2", again.Term())
		}
		w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseActive, again)
		if err := again.Advance(testnats.Context(t), w.checkpointAt(t, again, nil, s1), nil); err != nil {
			t.Fatalf("B's progress after it acquired again: %v", err)
		}
		if err := again.Checkpoint(testnats.Context(t)); err != nil {
			t.Fatalf("B's first state batch after it acquired again: %v", err)
		}
	})

	t.Run("B active; its activation compare-and-set fails; B stops and a higher term supersedes", func(t *testing.T) {
		const p = 10
		b, _, _ := w.contender(t, 0, config(p, holderB))
		takeKey(t, b)
		installBoth(t, b)
		c, _, _ := w.contender(t, 1, config(p, holderC))
		takeKey(t, c)

		_, err := b.Activate(testnats.Context(t))
		stop := requireStop(t, "B's activation after C took the key", err, store.ErrActivationRefused)
		if stop.Term != 1 {
			t.Fatalf("B's stop names term %d, want 1", stop.Term)
		}
		installBoth(t, c)
		owner, err := c.Activate(testnats.Context(t))
		if err != nil {
			t.Fatalf("C's activation: %v", err)
		}
		w.requireOwner(t, p, 2, holderC, listenerwire.FanoutPhaseActive, owner)
		w.requireVersions(t, copyStream, copySubject(p), 1, 2)
		w.requireVersions(t, mailboxStream, mailboxSubject(p), 1, 2)
	})

	t.Run("B active with A's stale fence version; B repairs only after its owner revision holds", func(t *testing.T) {
		const p = 11
		a, _, _ := w.contender(t, 0, config(p, holderA))
		takeKey(t, a)
		b, bJS, _ := w.acquire(t, 1, config(p, holderB))

		// Every version of B's mailbox fence is gone, and A's late install, which finds no version to
		// weigh its term against, stores its own: the fence's current version is a stale term's.
		w.deleteVersions(t, mailboxStream, mailboxSubject(p))
		if err := a.InstallMailboxFence(testnats.Context(t)); err != nil {
			t.Fatalf("A's install over the missing fence: %v", err)
		}
		stale := w.requireVersions(t, mailboxStream, mailboxSubject(p), 1)
		_, err := w.copyUnder(t, bJS, p, w.source(t, p), b.MailboxFence().Seq)
		requireRefusedByFence(t, "B's copy while A's stale version stands", err)

		if err := b.RefreshFences(testnats.Context(t)); err != nil {
			t.Fatalf("B's repair: %v", err)
		}
		repaired := w.requireVersions(t, mailboxStream, mailboxSubject(p), 2)
		if repaired[0].fence.FenceSeq != stale[0].seq || repaired[0].seq != b.MailboxFence().Seq {
			t.Fatalf("B's repaired version %+v, want it at its owner's sequence %d replacing A's at %d", repaired[0], b.MailboxFence().Seq, stale[0].seq)
		}
		w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseActive, b)
		if _, err := w.copyUnder(t, bJS, p, w.source(t, p), b.MailboxFence().Seq); err != nil {
			t.Fatalf("B's copy under its repaired fence: %v", err)
		}

		// Once the owner key has moved past B's revision, B's next repair writes no fence at all.
		c, _, _ := w.contender(t, 2, config(p, holderC))
		takeKey(t, c)
		copyBefore := w.versions(t, copyStream, copySubject(p))
		mailboxBefore := w.versions(t, mailboxStream, mailboxSubject(p))
		err = b.RefreshFences(testnats.Context(t))
		requireStop(t, "B's repair after C took the key", err, store.ErrFenceWriteFailed)
		if !errors.Is(err, store.ErrSuperseded) {
			t.Fatalf("B's repair after C took the key: %v, want it superseded", err)
		}
		if copyAfter := w.versions(t, copyStream, copySubject(p)); len(copyAfter) != len(copyBefore) || copyAfter[0].seq != copyBefore[0].seq {
			t.Fatalf("B's refused repair changed the copy fence from %+v to %+v", copyBefore, copyAfter)
		}
		if mailboxAfter := w.versions(t, mailboxStream, mailboxSubject(p)); len(mailboxAfter) != len(mailboxBefore) || mailboxAfter[0].seq != mailboxBefore[0].seq {
			t.Fatalf("B's refused repair changed the mailbox fence from %+v to %+v", mailboxBefore, mailboxAfter)
		}
	})

	t.Run("partition 0: A crashes before its control fence and B after it; neither activates; C's control fence refuses their writes", func(t *testing.T) {
		const p = 0
		controlStream, controlSubject := topology.ControlStream, store.ControlFenceSubject
		a, aJS, _ := w.contender(t, 0, config(p, holderA))
		takeKey(t, a)
		if err := a.InstallCopyFence(testnats.Context(t)); err != nil {
			t.Fatalf("A's copy fence: %v", err)
		}
		if err := a.InstallMailboxFence(testnats.Context(t)); err != nil {
			t.Fatalf("A's mailbox fence: %v", err)
		}
		// Partition 0 activates only once its control fence is installed too, and ENVOY_CONTROL
		// holds nothing before it.
		_, err := a.Activate(testnats.Context(t))
		requireStop(t, "A's activation with no control fence", err, store.ErrActivationRefused)
		w.requireOwner(t, p, 1, holderA, listenerwire.FanoutPhaseAcquiring, nil)
		if last := lastSeqOf(t, w, controlStream); last != 0 {
			t.Fatalf("%s holds messages through %d before any control fence, want none", controlStream, last)
		}

		b, bJS, _ := w.contender(t, 1, config(p, holderB))
		takeKey(t, b)
		installBoth(t, b)
		bVersion := w.requireVersions(t, controlStream, controlSubject, 2)
		if err := a.InstallControlFence(testnats.Context(t)); !errors.Is(err, store.ErrSuperseded) {
			t.Fatalf("A's late control-fence install: %v, want it refused as superseded", err)
		}
		_, err = passCopyUnder(t, aJS, store.Fence{Stream: controlStream, Subject: controlSubject})
		requireRefusedByFence(t, "A's pass copy under the control fence it never installed", err)

		c, _, _ := w.acquire(t, 2, config(p, holderC))
		_, err = b.Activate(testnats.Context(t))
		requireStop(t, "B's activation after C acquired", err, store.ErrActivationRefused)
		w.requireOwner(t, p, 3, holderC, listenerwire.FanoutPhaseActive, c)
		versions := w.requireVersions(t, controlStream, controlSubject, 2, 3)
		if owner, _ := w.ownerKey(t, p); owner.ControlFenceSeq == nil || *owner.ControlFenceSeq != versions[1].seq || c.ControlFence().Seq != versions[1].seq {
			t.Fatalf("partition 0's active owner key names the control fence at %v and C writes under %d, want C's version at %d", owner.ControlFenceSeq, c.ControlFence().Seq, versions[1].seq)
		}
		_, err = passCopyUnder(t, bJS, store.Fence{Stream: controlStream, Subject: controlSubject, Seq: bVersion[0].seq})
		requireRefusedByFence(t, "B's pass copy under its control fence after C's install", err)
	})
}

// An active owner writes its partition's liveness key, its holder and term, as Run starts, and
// again two seconds later (LivenessEvery), which the fake clock it runs on shows armed and then
// reaches with no wait; once the owner stops, Run returns its stop and renews nothing more.
func TestAnActiveOwnerRenewsItsLivenessEveryTwoSeconds(t *testing.T) {
	w := startWorld(t)
	const p = 0
	start := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	cfg := config(p, holderA)
	cfg.Clock = fake
	a, _, _ := w.acquire(t, 0, cfg)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx) }()

	first := w.awaitLiveness(t, p, 0)
	fake.AwaitArmedAt(t, "the liveness renewal", start.Add(2*time.Second))
	fake.Set(start.Add(2 * time.Second))
	renewed := w.awaitLiveness(t, p, first)
	fake.AwaitArmedAt(t, "the next liveness renewal", start.Add(4*time.Second))
	// The move to two seconds took the checkpoint's tick at one second too; its next is at three.
	fake.AwaitArmedAt(t, "the next checkpoint tick", start.Add(3*time.Second))

	// B takes the key; A's state batch at three seconds is refused and A stops, before its next
	// renewal comes due.
	b, _, _ := w.contender(t, 1, config(p, holderB))
	takeKey(t, b)
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, w.source(t, p)), nil); err != nil {
		t.Fatalf("A's progress: %v", err)
	}
	fake.Set(start.Add(3 * time.Second))
	requireStop(t, "A's Run after B took the key", testwait.Receive(t, "A's Run to return its stop", ran), store.ErrStateWriteRefused)
	fake.Set(start.Add(4 * time.Second))
	if _, revision, _ := w.liveness(t, p); revision != renewed {
		t.Fatalf("the stopped owner renewed its liveness: revision %d, want %d", revision, renewed)
	}
}

// liveness is partition's liveness key read at its bucket's leader, its revision, and whether it
// holds one.
func (w *world) liveness(t *testing.T, partition uint32) (listenerwire.FanoutLiveness, uint64, bool) {
	t.Helper()
	msg, err := w.ops.Leader("KV_"+topology.FanoutLivenessBucket).LastBySubject(testnats.Context(t), "KV_"+topology.FanoutLivenessBucket,
		"$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(partition))

	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutLiveness{}, 0, false
	}
	if err != nil {
		t.Fatalf("read partition %d's liveness at the leader: %v", partition, err)
	}
	record, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's liveness: %v", partition, err)
	}
	return record, msg.Sequence, true
}

// awaitLiveness waits until partition's liveness key holds holder A's term 1 at a revision above
// after, and returns that revision.
func (w *world) awaitLiveness(t *testing.T, partition uint32, after uint64) uint64 {
	t.Helper()
	return testwait.Until(t, "the owner's liveness renewal", func() (uint64, bool) {
		record, revision, ok := w.liveness(t, partition)
		return revision, ok && revision > after && record.Holder == holderA && record.Term == 1
	})
}

// A contender that finds the partition's liveness key gone reads it again, and where that read
// answers not found too, through the guard's reads at the stream's leader. The drained owner's
// liveness key, its delete marker, is listed at the guard's index read; the rig's proxy holds the
// guard's get of the key while the operator purges the key's subject from the stream, as the
// bucket's age takes the marker, within the guard read's wait (store.LivenessRequestWait), so the
// get finds no message, and the guard reads the index again, finds the key gone, and answers it
// absent: the contender takes the owner key, with no unavailable answer and no alert. A reader
// that took that get's "no message" for a record its leader cannot read would refuse the step
// unavailable.
func TestALivenessKeyThatAgesOutBetweenTheReadsIsAbsent(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	const p = 0
	w.acquire(t, 0, config(p, holderA))
	key := store.LivenessKey(p)
	subject := fanouttest.LivenessSubject(key)
	bucket, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(ctx, topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open the liveness bucket: %v", err)
	}
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: holderA, Term: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(ctx, key, value); err != nil {
		t.Fatalf("renew A's liveness: %v", err)
	}
	if err := bucket.Delete(ctx, key); err != nil {
		t.Fatalf("delete A's liveness key as its drain does: %v", err)
	}
	logs := &logtest.Recorder{}
	cfg := config(p, holderB)
	cfg.Logger = slog.New(logs)
	b, _, proxy := w.contender(t, 1, cfg)
	defer b.Close()
	held := proxy.Withhold(fanouttest.MessageGet(fanouttest.LivenessStream), fanouttest.LastRead(subject))
	done := make(chan error, 1)
	go func() { done <- b.TakeOwnerKeyIfFree(ctx) }()
	testwait.Receive(t, "the guard's get of the liveness key", held.Held())
	stream, err := w.ops.JetStream(fanouttest.LivenessStream).Stream(ctx, fanouttest.LivenessStream)
	if err != nil {
		t.Fatalf("open %s: %v", fanouttest.LivenessStream, err)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject(subject)); err != nil {
		t.Fatalf("purge %s from %s as its age would: %v", subject, fanouttest.LivenessStream, err)
	}
	testwait.Until(t, "the drained owner's liveness marker to leave the bucket", func() (uint64, bool) {
		status, err := w.ops.Leader(fanouttest.LivenessStream).StreamStatus(ctx, fanouttest.LivenessStream, subject)
		if err != nil {
			t.Fatalf("read the liveness bucket's index of %s: %v", key, err)
		}
		return status.Subjects[subject], status.Subjects[subject] == 0
	})
	held.Release()
	if err := testwait.Receive(t, "B's step 1", done); err != nil {
		t.Fatalf("B's step 1 over a liveness key that aged out between its reads: %v", err)
	}
	if fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.LivenessStream, key) {
		t.Fatal("B alerted that the liveness key that aged out between its reads is unavailable")
	}
	w.requireOwner(t, p, b.Term(), holderB, listenerwire.FanoutPhaseAcquiring, nil)
}

// A nonce key whose purge marker lands between the guard's reads is absent: another activation's
// key for a copy is listed at the guard's index read, the rig's proxy holds the guard's get of it
// while the operator purges the key, and the get finds the purge marker. The owner creates its own
// key over that marker and stores the copy under its own nonce.
func TestANonceKeyWhosePurgeMarkerLandsBetweenTheReadsIsAbsent(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	const p = 0
	owner, _, proxy := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, owner, 0)
	src := w.storedSource(t, w.source(t, p))
	write := copyTo(src, sid(p), ctxN(1))
	copyID := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject), write.Mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
	key := store.NonceKey(p, copyID)
	other := id.New()
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutNonce{Nonce: other, SettleSeq: src.Seq})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ops.Leader(stateStream).PublishIfLastSubjectSequence(ctx, stateStream, bus.SubjectWrite{Subject: stateSubject(key), Data: value}, "", 0); err != nil {
		t.Fatalf("store another activation's nonce key: %v", err)
	}
	held := proxy.Withhold(fanouttest.MessageGet(stateStream), fanouttest.LastRead(stateSubject(key)))
	done := make(chan error, 1)
	go func() {
		_, err := cw.Store(ctx, write, src)
		done <- err
	}()
	testwait.Receive(t, "the guard's get of the nonce key", held.Held())
	bucket, err := w.ops.JetStream(stateStream).KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	if err := bucket.Purge(ctx, key); err != nil {
		t.Fatalf("purge the other activation's nonce key: %v", err)
	}
	held.Release()
	if err := testwait.Receive(t, "the copy's store", done); err != nil {
		t.Fatalf("the copy's store over a nonce key purged between the guard's reads: %v", err)
	}
	if got, ok := w.nonceKeys(t, p)[copyID]; !ok || got.Nonce == other {
		t.Fatalf("the copy's nonce key holds %+v (present %t), want the owner's own nonce, not the purged %s", got, ok, other)
	}
}

// removeOwnerKey deletes partition's owner key as the operator, or purges it where operation is
// PURGE, and returns the marker that is then the key's last message.
func (w *world) removeOwnerKey(t *testing.T, partition uint32, operation string) bus.SubjectMessage {
	t.Helper()
	ctx := testnats.Context(t)
	bucket, err := w.ops.JetStream(stateStream).KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	key := store.OwnerKey(partition)
	switch operation {
	case "DEL":
		err = bucket.Delete(ctx, key)
	case "PURGE":
		err = bucket.Purge(ctx, key)
	default:
		t.Fatalf("no KV operation %q removes a key", operation)
	}
	if err != nil {
		t.Fatalf("%s partition %d's owner key: %v", operation, partition, err)
	}
	marker := fanouttest.LastOn(t, w.ops.Leader(stateStream), stateStream, stateSubject(key))
	if got := natsgo.Header(marker.Header).Get("KV-Operation"); got != operation {
		t.Fatalf("partition %d's owner key holds operation %q at %d, want %s", partition, got, marker.Sequence, operation)
	}
	return marker
}

// A contender reads its partition's owner key at envoy_fanout's leader, so no other copy of the
// bucket decides its write. Replica A owns the partition and replica C acquires it over A's
// revision; the rig's proxy then answers replica B's next bucket read of the key with the answer
// such a read drew before C's writes, as a follower behind them answers a direct get. B writes the
// key once, at one term above C's, and the stream takes that write: no attempt goes to a revision
// the key has left. C takes every step before B starts, since a contender's step 1 leaves its
// checkpoint rewrite running, a batch conditioned on the owner key, and while one is in process the
// stream's leader refuses every other write conditioned on the key (10164).
func TestATakeoverReadsTheOwnerKeyAtTheLeader(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	const p = 0
	w.acquire(t, 0, config(p, holderA))
	_, revision, _ := w.stateAt(t, store.OwnerKey(p))
	owner := stateSubject(store.OwnerKey(p))
	read := fanouttest.DirectLastGet(stateStream, owner)
	b, bJS, proxy := w.contender(t, 1, config(p, holderB))
	defer b.Close()
	recorded := proxy.RecordAnswers(read, "")
	var behind testnats.Answer
	testwait.Until(t, "a bucket read of the owner key that answers A's revision", func() (string, bool) {
		answer, err := bJS.Conn().RequestWithContext(ctx, read, nil)
		if err != nil {
			t.Fatalf("read the owner key through the bucket: %v", err)
		}
		answers := recorded.Answers()
		behind = answers[len(answers)-1]
		seq := answer.Header.Get(jetstream.SequenceHeader)
		return seq, seq == strconv.FormatUint(revision, 10)
	})
	w.acquire(t, 2, config(p, holderC))

	proxy.StaleAnswers(read, "", 1, behind)
	writes := proxy.RecordAnswers(owner, "")
	takeKey(t, b)
	answers := writes.Answers()
	got := make([]string, len(answers))
	for i, answer := range answers {
		got[i] = string(answer.Data)
	}
	if len(got) != 1 || strings.Contains(got[0], `"error"`) {
		t.Fatalf("B's writes of the owner key were answered %q, want one write the stream takes: a read that a follower behind C's writes answered spent an attempt", got)
	}
	w.requireOwner(t, p, 3, holderB, listenerwire.FanoutPhaseAcquiring, nil)
}

// A contender acts on what envoy_fanout's leader holds on the owner key. Replica A owns each row's
// partition, the row changes the key, and replica B then takes it. Where the operator deleted or
// purged the key, B reads the marker as no key and creates the key over it, expecting the marker's
// sequence, at one term above the fences A installed. Where the leader lists the key and cannot
// read it, which the rig's proxy stands in for by answering "no message" to every leader get of
// the key, B writes nothing, counts the key once under writer fanout and answers unavailable; once
// the key reads again, the same contender takes it.
func TestATakeoverActsOnWhatTheLeaderHoldsOnTheOwnerKey(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)

	for i, operation := range []string{"DEL", "PURGE"} {
		t.Run("the key's last message a "+operation+" marker", func(t *testing.T) {
			p := uint32(i)
			w.acquire(t, 0, config(p, holderA))
			marker := w.removeOwnerKey(t, p, operation)
			b, _, _ := w.contender(t, 1, config(p, holderB))
			defer b.Close()
			takeKey(t, b)
			w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseAcquiring, nil)
			created := fanouttest.LastOn(t, w.ops.Leader(stateStream), stateStream, stateSubject(store.OwnerKey(p)))
			if got, want := natsgo.Header(created.Header).Get(jetstream.ExpectedLastSubjSeqHeader), strconv.FormatUint(marker.Sequence, 10); got != want {
				t.Fatalf("B's owner key at %d was written expecting the key's last sequence at %q, want the %s marker's %s", created.Sequence, got, operation, want)
			}
		})
	}

	t.Run("a key its leader lists and cannot read", func(t *testing.T) {
		const p = 2
		w.acquire(t, 0, config(p, holderA))
		cfg, registry := guarded(p, holderB)
		b, _, proxy := w.contender(t, 1, cfg)
		defer b.Close()
		owner := stateSubject(store.OwnerKey(p))
		unreadable := proxy.NoMessageAnswers(t, fanouttest.MessageGet(stateStream), lastBySubject(owner), testnats.UntilReleased)
		proxy.TakeSubjects(t)
		requireUnavailable(t, "the takeover's read of the owner key", b.TakeOwnerKey(ctx), registry, stateStream, 1, proxy, owner, stateSubject(listenerwire.CheckpointKey(p)))
		unreadable.Release()
		takeKey(t, b)
		w.requireOwner(t, p, 2, holderB, listenerwire.FanoutPhaseAcquiring, nil)
	})
}
