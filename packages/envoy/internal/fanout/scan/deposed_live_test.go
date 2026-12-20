//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// startArmOn runs cfg's arm on conn, a connection through proxy whose answers the test set before
// the arm sends anything, until the test ends, it crashes or it drains.
func (w *world) startArmOn(t *testing.T, conn *natsgo.Conn, proxy *testnats.Proxy, cfg scan.Config) *replica {
	t.Helper()
	arm, err := scan.New(conn, cfg)
	if err != nil {
		t.Fatalf("the arm of %s: %v", cfg.Holder, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &replica{Arm: arm, holder: cfg.Holder, conn: conn, proxy: proxy, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- arm.Run(ctx) }()
	t.Cleanup(func() { r.crash(t) })
	return r
}

// request sends body on subject through conn and returns once the server answered it.
func request(t *testing.T, conn *natsgo.Conn, subject, body string) {
	t.Helper()
	if _, err := conn.RequestWithContext(testnats.Context(t), subject, []byte(body)); err != nil {
		t.Fatalf("request %s on %s: %v", body, subject, err)
	}
}

// (dl1) At a takeover the owner rewrites its checkpoint unchanged under the sequence it read, so
// the acknowledgement witnesses the read, and reads its state until an answer returns that
// witnessed message: a checkpoint read a deposed leader answers with an older checkpoint is refused
// at the rewrite and made again, one a failed load answers with no message decides nothing and is
// made again, and a state read that answers no message before the witness is made again. Replica
// A's owner registers a context, checkpoints it, then a second one, and checkpoints that; B's proxy
// records A's checkpoint read between the two. A crashes, and B takes over with its first reads
// answered as the row says. B's activation commits a checkpoint no lower than A's last, and B
// copies a direct message of the session into both contexts: it lost neither registration and
// started neither from an older checkpoint nor from the stream's first sequence.
func TestATakeoverWitnessesItsCheckpointAndReadsItsStateUpToTheWitness(t *testing.T) {
	for _, row := range []struct {
		name                     string
		staleState, staleCheckpt bool
		failedCheckpoint         bool
	}{
		{name: "the checkpoint read is fresh and the state read stale", staleState: true},
		{name: "both reads stale", staleState: true, staleCheckpt: true},
		{name: "the checkpoint read fails", failedCheckpoint: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_witness", 0)
			bConn, bProxy := w.rig.ConnectFanout(t, 1)
			a := w.startArm(t, 0, w.config("replica-a", unbounded))
			w.awaitOwned(t, a.Arm, "replica A to own the partition")
			w.awaitCheckpoint(t, 0, w.register(t, sid, ctxN(1), alpha))
			w.awaitMarker(t, sid, ctxN(1))

			checkpointRead := fanouttest.LastRead(fanouttest.StateSubject(store.CheckpointKey(0)))
			recorded := bProxy.RecordAnswers(fanouttest.MessageGet(fanouttest.StateStream), checkpointRead)
			request(t, bConn, fanouttest.MessageGet(fanouttest.StateStream), checkpointRead)
			older := recorded.Answers()[0]

			w.awaitCheckpoint(t, 0, w.register(t, sid, ctxN(2), alpha))
			w.awaitMarker(t, sid, ctxN(2))
			committed := w.checkpoint(t, 0)
			state := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream,
				fanouttest.StateSubject("context."+sid+"."+contextOf(t, sid, ctxN(2))))
			a.crash(t)

			var replaced []*testnats.ReplacedAnswers
			if row.staleState {
				read := fanouttest.StateReadOf(t, w.ops.Leader(fanouttest.StateStream), state.Sequence, store.OwnerKey(0), store.CheckpointKey(0))
				replaced = append(replaced, bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), read, 1))
			}
			if row.staleCheckpt {
				replaced = append(replaced, bProxy.StaleAnswers(fanouttest.MessageGet(fanouttest.StateStream), checkpointRead, 1, older))
			}
			if row.failedCheckpoint {
				replaced = append(replaced, bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), checkpointRead, 1))
			}
			cfg := w.config("replica-b", unbounded)
			cfg.CheckpointEvery = time.Hour
			b := w.startArmOn(t, bConn, bProxy, cfg)
			w.awaitOwned(t, b.Arm, "replica B to take the partition over")
			for _, r := range replaced {
				fanouttest.RequireReplaced(t, "B's takeover read", r)
			}
			if got := w.checkpoint(t, 0); got < committed {
				t.Fatalf("B's activation committed the checkpoint at %d, below A's last, %d", got, committed)
			}
			mail := w.directMail(t, sid)
			w.awaitCopies(t, "after B's takeover", sid, ctxN(1), mail)
			w.awaitCopies(t, "after B's takeover", sid, ctxN(2), mail)
		})
	}
}

// gapRig is a partition whose owner, replica A, pulled and processed f0 and f, two topic sources no
// context follows, and the direct message m1, committing none of them, and then crashed: its pull
// holds them on the partition's durable, so the first delivery of replica B's owner, which takes
// the partition over at once, shows a gap from A's checkpoint, and B reads the sources it skipped
// from the stream, each by its own sequence (store.Owner.ReadSkipped). B's connection runs through
// bProxy, whose answers the row sets before B starts.
type gapRig struct {
	*world
	sid       string
	m1, f0, f uint64
	bConn     *natsgo.Conn
	bProxy    *testnats.Proxy
}

func startGapRig(t *testing.T) *gapRig {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{})
	r := &gapRig{world: w, sid: w.sessionIn(t, "ses_gap", 0)}
	r.bConn, r.bProxy = w.rig.ConnectFanout(t, 1)
	cfg := w.config("replica-a", unbounded)
	cfg.CheckpointEvery = time.Hour
	cfg.Authority.PassEvery = time.Hour
	a := w.startArm(t, 0, cfg)
	w.awaitOwned(t, a.Arm, "replica A to own the partition")
	w.register(t, r.sid, ctxN(1), alpha)
	w.awaitMarker(t, r.sid, ctxN(1))
	r.f0, r.f = w.topic(t, gamma), w.topic(t, gamma)
	if r.f != r.f0+1 {
		t.Fatalf("the sources f0 and f are at %d and %d, want them one after the other", r.f0, r.f)
	}
	r.m1 = w.directMail(t, r.sid)
	w.awaitCopies(t, "A's copy of m1", r.sid, ctxN(1), r.m1)
	a.crash(t)
	return r
}

// streamInfo is the subject of a STREAM.INFO of ENVOY_NOTIFICATIONS, and deletedDetails the part of
// the gap read's request that asks it for the stream's deleted list.
const deletedDetails = `"deleted_details"`

var streamInfo = "$JS.API.STREAM.INFO." + bus.Stream

// bRun is the run of replica B's owner: err is why it ended, once done is closed.
type bRun struct {
	done chan struct{}
	err  error
}

// ended reports whether B's run has ended.
func (b *bRun) ended() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// startB activates replica B's owner of the partition on the rig's connection, at once, as A's
// crash left it, with a logger into logs and clk its clock, the wall clock for nil, and runs it
// until the test ends.
func (r *gapRig) startB(t *testing.T, logs *logtest.Recorder, clk clock.Clock) *bRun {
	t.Helper()
	cfg := r.config("replica-b", unbounded)
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(logs)
	cfg.Clock = clk
	p, err := scan.Activate(testnats.Context(t), r.bConn, cfg, 0)
	if err != nil {
		t.Fatalf("B's activation of the partition: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &bRun{done: make(chan struct{})}
	go func() {
		defer close(run.done)
		run.err = p.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "B's run to end", run.done)
		p.Close()
	})
	return run
}

// deleteF deletes f as the operator: an interior delete, between f0 and m1, which the stream's
// deleted list names.
func (r *gapRig) deleteF(t *testing.T) {
	t.Helper()
	stream, err := r.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	if err := stream.DeleteMsg(testnats.Context(t), r.f); err != nil {
		t.Fatalf("delete f at %d: %v", r.f, err)
	}
}

// purgeThroughF takes the stream's front past f as the operator, as age takes it: the stream's
// first sequence passes f, and nothing below it is on the deleted list.
func (r *gapRig) purgeThroughF(t *testing.T) {
	t.Helper()
	stream, err := r.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(r.f+1)); err != nil {
		t.Fatalf("take the stream's front past f, at %d: %v", r.f, err)
	}
}

// requireNoAlert fails the test where logs hold a damage alert (fanouttest.DamageAlert).
func requireNoAlert(t *testing.T, logs *logtest.Recorder, what string) {
	t.Helper()
	if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); ok {
		t.Fatalf("%s: B alerted on %s at %d", what, stream, seq)
	}
}

// awaitBCopies waits until the session's mailbox in its first context holds a copy of each source
// of want, once each and in that order, and nothing else, failing the test at once where B's run
// ends first.
func (r *gapRig) awaitBCopies(t *testing.T, what string, b *bRun, want ...uint64) {
	t.Helper()
	copied := testwait.Until(t, fmt.Sprintf("%s: the copies %v in the mailbox", what, want), func() ([]uint64, bool) {
		if b.ended() {
			return nil, true
		}
		got := r.copiedSources(t, r.sid, ctxN(1))
		return got, slices.Equal(got, want)
	})
	if copied == nil {
		t.Fatalf("%s: B's owner ended its run with %v before the mailbox held the copies %v", what, b.err, want)
	}
}

// (dl2) The read of a skipped range ends only at an answer at or past the delivery that showed the
// gap: a read that answers no message below it, with the stream's information answered from a
// prefix that ends below the delivery, as a deposed leader answers them all, decides nothing, and
// the owner takes none of the later sources until a read reaches that delivery. It reads the gap
// again a retry interval later, and pulls nothing meanwhile. B's reads of f answer no message, and
// its stream information is one recorded before m2, its first delivery, was stored: while the
// answers hold, B reads f again, at most once a retry interval and with nothing more stored, and
// copies nothing past m1; once they end, its next read takes f and m2, and the mailbox holds m1 and
// m2 once each, in order.
func TestASkippedRangeReadThatAnswersNoMessageTakesNoLaterSource(t *testing.T) {
	r := startGapRig(t)
	recorded := r.bProxy.RecordAnswers(streamInfo, deletedDetails)
	request(t, r.bConn, streamInfo, `{"deleted_details":true}`)
	m2 := r.directMail(t, r.sid)
	at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	info := r.bProxy.StaleAnswers(streamInfo, deletedDetails, testnats.UntilReleased, recorded.Answers()[0])
	var logs logtest.Recorder
	b := r.startB(t, &logs, nil)

	fanouttest.RequireReplaced(t, "B's first read of the gap at f", at)
	reread := fanouttest.AwaitRereads(t, "B's reads of the gap at f", at, r.config("replica-b", unbounded).RetryEvery, func() bool {
		return b.ended() || len(r.copiedSources(t, r.sid, ctxN(1))) > 1
	})
	if copied := r.copiedSources(t, r.sid, ctxN(1)); !slices.Equal(copied, []uint64{r.m1}) {
		t.Fatalf("while B's reads of the gap answer no message, the mailbox holds copies of %v, want m1's alone (%d): B took a source past the gap", copied, r.m1)
	}
	if !reread {
		t.Fatalf("B's owner ended its run with %v while its reads of the gap answered no message", b.err)
	}
	requireNoAlert(t, &logs, "on a record its stale reads could not weigh")
	at.Release()
	info.Release()
	r.awaitBCopies(t, "once B's reads answer", b, r.m1, m2)
}

// (dl13) Fan-out's layout durables have no filter, so the owner reads each sequence a delivery
// skipped (store.Owner.ReadSkipped): one that reads whole is taken; one below the first sequence
// of the stream's information has left by age, and the owner stops, with no alert, for R6's
// restart path below the stream's first sequence (store.ErrLeftByAge); one the deleted list at the
// stream's leader names is passed; any other is undecided: the owner takes nothing past it and
// reads it and the deleted list again a retry interval later, and raises the damage alert, an
// Error log naming the stream and the sequence, and stops (store.ErrDamaged, store.DamagedError)
// only where a read store.DamageRecheck or more after the first, by the owner's clock, misses it
// too.
func TestASkippedSequenceIsDamageOnlyWhereTwoReadsThirtySecondsApartMissIt(t *testing.T) {
	t.Run("an aged-out sequence", func(t *testing.T) {
		// B's reads of f0 answer no message, and the stream's front leaves past f, as age takes it:
		// B stops at f0 once a read finds it below the first sequence.
		r := startGapRig(t)
		r.directMail(t, r.sid)
		at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f0), testnats.UntilReleased)
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		fanouttest.RequireReplaced(t, "B's first read of f0", at)
		r.purgeThroughF(t)
		testwait.Receive(t, "B's owner to stop at f0, below the stream's first sequence", b.done)
		if !errors.Is(b.err, store.ErrLeftByAge) {
			t.Fatalf("B's owner ended its run with %v, want its stop for a sequence that left by age (store.ErrLeftByAge)", b.err)
		}
		requireNoAlert(t, &logs, "at a sequence that left by age")
		r.requireCopies(t, "at B's stop", r.sid, ctxN(1), r.m1)
	})
	t.Run("a listed deletion", func(t *testing.T) {
		r := startGapRig(t)
		r.deleteF(t)
		m2 := r.directMail(t, r.sid)
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		r.awaitBCopies(t, "B's copy of m2 past the deleted f", b, r.m1, m2)
		requireNoAlert(t, &logs, "at a sequence the deleted list names")
	})
	t.Run("a sequence one read dropped", func(t *testing.T) {
		// B's first read of f answers no message, and its next returns f: B takes f and m2 on that
		// read again, with nothing more stored, rather than at a later delivery.
		r := startGapRig(t)
		m2 := r.directMail(t, r.sid)
		at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), 1)
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		fanouttest.RequireReplaced(t, "B's first read of f", at)
		r.awaitBCopies(t, "B's copy of m2 once its read of f again returns f", b, r.m1, m2)
		if reads := at.Requests(); reads < 2 {
			t.Fatalf("B read f %d times before it copied m2, want a read again after the one that answered no message", reads)
		}
		requireNoAlert(t, &logs, "at a sequence one read missed")
	})
	t.Run("a stale deleted list", func(t *testing.T) {
		// f is deleted, and B's first read of the deleted list is answered from before the delete:
		// B passes f at its next read, whose list names it.
		r := startGapRig(t)
		m2 := r.directMail(t, r.sid)
		recorded := r.bProxy.RecordAnswers(streamInfo, deletedDetails)
		request(t, r.bConn, streamInfo, `{"deleted_details":true}`)
		r.deleteF(t)
		info := r.bProxy.StaleAnswers(streamInfo, deletedDetails, 1, recorded.Answers()[0])
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		fanouttest.RequireReplaced(t, "B's first read of the deleted list", info)
		r.awaitBCopies(t, "B's copy of m2 once a deleted list names f", b, r.m1, m2)
		if reads := info.Requests(); reads < 2 {
			t.Fatalf("B read the deleted list %d times before it copied m2, want a read again after the stale one", reads)
		}
		requireNoAlert(t, &logs, "at a sequence the second deleted list names")
	})
	t.Run("real damage", func(t *testing.T) {
		// Every read of f answers no message, and no deleted list names it (damageB): B's arm does
		// not take the partition again while the damage holds, and the mailbox holds no copy past
		// m1.
		r := startGapRig(t)
		b, _, _ := r.damageB(t)
		fanouttest.RequireNotTakenAgain(t, r.ops, 0, func() bool { return len(b.Owned()) > 0 })
		r.requireCopies(t, "after B's stop", r.sid, ctxN(1), r.m1)
	})
}

// damageB runs replica B as an arm, which takes the partition once A's liveness ages out, on a
// clock whose time the test moves (advance) and whose waits run on the wall clock, with every read
// of f answered no message (at) and no deleted list naming f: B's owner reads f again with no alert
// until the test moves the clock past store.DamageRecheck, and at its next read alerts, naming the
// stream and f, and stops (store.ErrDamaged, store.DamagedError), with no copy past m1.
func (r *gapRig) damageB(t *testing.T) (b *replica, advance func(time.Duration), at *testnats.ReplacedAnswers) {
	t.Helper()
	r.directMail(t, r.sid)
	at = r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	held := clocktest.Held()
	var logs logtest.Recorder
	cfg := r.config("replica-b", unbounded)
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(&logs)
	cfg.Clock = clocktest.WithNow(clock.Real(), held.Now)
	b = r.startArmOn(t, r.bConn, r.bProxy, cfg)
	fanouttest.RequireReplaced(t, "B's first read of f", at)
	if !fanouttest.AwaitRereads(t, "B's reads of f", at, cfg.RetryEvery, func() bool { return len(b.Owned()) == 0 }) {
		t.Fatalf("B's owner stopped with %v before a read store.DamageRecheck after its first miss of f", fanouttest.LoggedError(logs.Records(), store.ErrDamaged))
	}
	requireNoAlert(t, &logs, "before a read store.DamageRecheck after its first miss")
	r.requireCopies(t, "while B's reads of f miss it", r.sid, ctxN(1), r.m1)
	held.Advance(store.DamageRecheck)
	testwait.Until(t, "B's owner to stop at f", func() ([]uint32, bool) {
		owned := b.Owned()
		return owned, len(owned) == 0
	})
	if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); !ok || stream != bus.Stream || seq != r.f {
		t.Fatalf("B's alert names %s at %d (alerted: %t), want %s at %d", stream, seq, ok, bus.Stream, r.f)
	}
	var damaged *store.DamagedError
	if stop := fanouttest.LoggedError(logs.Records(), store.ErrDamaged); !errors.As(stop, &damaged) || damaged.Stream != bus.Stream || damaged.Seq != r.f {
		t.Fatalf("B's owner stopped with %v, want its stop at the damaged record of %s at %d", stop, bus.Stream, r.f)
	}
	r.requireCopies(t, "after B's stop", r.sid, ctxN(1), r.m1)
	return b, held.Advance, at
}

// (dl13) A replica whose owner stopped at damage holds the partition (store.DamageHold): it reads
// the damaged record again each store.DamageRelease, on its clock, and takes the partition again
// within store.DamageRelease once the record reads whole, the deleted list names it, or the
// stream's first sequence passes it, and not while none of these holds. B's owner stops at the
// damaged f (damageB); B reads f again only once store.DamageRelease has passed, and holds the
// partition while every read of f answers no message; then each row ends the damage, and B takes
// the partition again once store.DamageRelease more has passed (fanouttest.RequireDamageRelease).
func TestADamagedPartitionIsTakenAgainOnceItsRecordReadsWholeIsDeletedOrLeaves(t *testing.T) {
	for _, row := range []struct {
		name string
		end  func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers)
	}{
		{"the record reads whole", func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { at.Release() }},
		{"the deleted list names the record", func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { r.deleteF(t) }},
		{"the stream's first sequence passes the record", func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { r.purgeThroughF(t) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startGapRig(t)
			b, advance, at := r.damageB(t)
			fanouttest.RequireNotTakenAgain(t, r.ops, 0, func() bool { return len(b.Owned()) > 0 })
			fanouttest.RequireDamageRelease(t, r.ops, 0, advance, at, func() { row.end(t, r, at) })
		})
	}
}

// (dl14) The partition's first owner creates the owner key in one atomic batch with the partition's
// initial checkpoint (store.Contender.TakeOwnerKey), so a later term that finds an owner key finds a
// checkpoint beside it, and reads none only from a deposed leader or a failed load, which it reads
// again. Replica A, the partition's first contender, crashes before that batch reaches the stream
// (its checkpoint message held back), during it (its commit held back after the checkpoint message
// reached the stream), or after it (its copy fence's install held back); in each row replica B takes
// the partition over and copies a direct message within 120 s of A's crash.
func TestAFirstOwnerCrashedAroundItsOwnerKeysCreationIsTakenOver(t *testing.T) {
	for _, row := range []struct {
		name, subject string
	}{
		{"before the owner key's creation", fanouttest.StateSubject(store.CheckpointKey(0))},
		{"during the owner key's creation", fanouttest.StateSubject(store.OwnerKey(0))},
		{"after the owner key's creation", native.CopyFenceSubject(0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_first", 0)
			w.register(t, sid, ctxN(1), alpha)
			aConn, aProxy := w.rig.ConnectFanout(t, 0)
			held := aProxy.Withhold(row.subject, "")
			a := w.startArmOn(t, aConn, aProxy, w.config("replica-a", unbounded))
			testwait.Receive(t, "A's write to be held back", held.Held())
			a.crash(t)
			crashed := time.Now()

			b := w.startArm(t, 1, w.config("replica-b", unbounded))
			w.awaitOwned(t, b.Arm, "replica B to take the partition over")
			w.awaitMarker(t, sid, ctxN(1))
			mail := w.directMail(t, sid)
			w.awaitCopies(t, "B's copy", sid, ctxN(1), mail)
			if took := time.Since(crashed); took > fanouttest.RetryBound {
				t.Fatalf("B took the partition over and copied %v after A's crash, past %v", took, fanouttest.RetryBound)
			}
		})
	}
}
