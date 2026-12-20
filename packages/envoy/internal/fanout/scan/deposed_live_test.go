//go:build natslive

package scan_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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
// holds them on the partition's durable, so replica B's first delivery after the takeover shows a
// gap from A's checkpoint, and B reads the sources it skipped from the stream (store.Owner.ReadSkipped),
// reading f by the read from the sequence after f0. B's connection runs through bProxy, whose
// answers the row sets before B starts.
type gapRig struct {
	*world
	sid           string
	m1, f0, f     uint64
	bConn         *natsgo.Conn
	bProxy        *testnats.Proxy
	streamInfoReq string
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

// startB starts replica B on the rig's connection, with a logger into logs.
func (r *gapRig) startB(t *testing.T, logs *logtest.Recorder) *replica {
	t.Helper()
	cfg := r.config("replica-b", unbounded)
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(logs)
	return r.startArmOn(t, r.bConn, r.bProxy, cfg)
}

// (dl2) The read of a skipped range ends only at an answer at or past the delivery that showed the
// gap: a read that answers no message below it, with the stream's information answered from a
// prefix that ends below the delivery, as a deposed leader answers them all, decides nothing, and
// the owner takes none of the later sources until a read reaches that delivery. B's reads of f,
// from the sequence after f0 and by its own sequence, answer no message, and its stream information
// is one recorded before the crash. Neither m2, stored before B starts, nor m3, stored after B's
// first read of the gap, is copied while the answers hold; once they end, a later delivery's read
// takes every source, and the mailbox holds m1, m2, m3 and m4 once each, in order.
func TestASkippedRangeReadThatAnswersNoMessageTakesNoLaterSource(t *testing.T) {
	r := startGapRig(t)
	recorded := r.bProxy.RecordAnswers(streamInfo, deletedDetails)
	request(t, r.bConn, streamInfo, `{"deleted_details":true}`)
	m2 := r.directMail(t, r.sid)
	next := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(r.f, ">"), testnats.UntilReleased)
	at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	info := r.bProxy.StaleAnswers(streamInfo, deletedDetails, testnats.UntilReleased, recorded.Answers()[0])
	var logs logtest.Recorder
	r.startB(t, &logs)

	fanouttest.RequireReplaced(t, "B's first read of the gap at f", next)
	m3 := r.directMail(t, r.sid)
	testwait.Until(t, "B to read the gap again at a later delivery, or to copy m2 or m3", func() (string, bool) {
		copied := r.copiedSources(t, r.sid, ctxN(1))
		return fmt.Sprintf("%d reads of the gap at f, copies %v", next.Requests(), copied), next.Requests() >= 2 || len(copied) > 1
	})
	if copied := r.copiedSources(t, r.sid, ctxN(1)); !slices.Equal(copied, []uint64{r.m1}) {
		t.Fatalf("while B's reads of the gap answer no message, the mailbox holds copies of %v, want m1's alone (%d): B took a source past the gap", copied, r.m1)
	}
	if _, _, ok := fanouttest.DamageAlert(logs.Records()); ok {
		t.Fatal("B alerted on a record its stale reads could not weigh")
	}
	for _, rule := range []*testnats.ReplacedAnswers{next, at, info} {
		rule.Release()
	}
	m4 := r.directMail(t, r.sid)
	r.awaitCopies(t, "once B's reads answer", r.sid, ctxN(1), r.m1, m2, m3, m4)
}

// (dl13) A record that the stream stores and cannot load, which the durable passes and every read
// answers no message for, and which the stream's deleted list does not list, stops the owner at
// that sequence with an alert, an Error log naming the stream and the sequence, and a stop of its
// own (store.ErrDamaged, store.DamagedError); a sequence the deleted list names is passed. B's
// reads of f, from the sequence after f0 and by its own sequence, answer no message while the
// stream's deleted list, read at its leader, does not name f: B alerts naming ENVOY_NOTIFICATIONS
// and f, within the bound that its takeover and one read take, and copies neither m2, stored
// before B starts, nor anything past f. Where f was deleted, its read from the sequence after f0
// answers no message and the deleted list names it: B passes it, alerts on nothing, and copies m2.
func TestARecordNoReadReturnsStopsTheOwnerWithAnAlert(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		name := "a record the stream cannot load"
		if deleted {
			name = "an interior delete the deleted list names"
		}
		t.Run(name, func(t *testing.T) {
			r := startGapRig(t)
			if deleted {
				stream, err := r.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
				if err != nil {
					t.Fatalf("open %s: %v", bus.Stream, err)
				}
				if err := stream.DeleteMsg(testnats.Context(t), r.f); err != nil {
					t.Fatalf("delete f at %d: %v", r.f, err)
				}
			}
			m2 := r.directMail(t, r.sid)
			r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(r.f, ">"), testnats.UntilReleased)
			if !deleted {
				r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
			}
			var logs logtest.Recorder
			started := time.Now()
			r.startB(t, &logs)
			if deleted {
				r.awaitCopies(t, "B's copy of m2 past the deleted f", r.sid, ctxN(1), r.m1, m2)
				if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); ok {
					t.Fatalf("B alerted on %s at %d, a sequence the deleted list names", stream, seq)
				}
				return
			}
			alertBound := fanouttest.ReplicaLossBound + 10*time.Second
			ctx, cancel := context.WithDeadline(testnats.Context(t), started.Add(alertBound))
			defer cancel()
			for {
				if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); ok {
					if stream != bus.Stream || seq != r.f {
						t.Fatalf("B alerted on %s at %d, want %s at %d", stream, seq, bus.Stream, r.f)
					}
					break
				}
				if copied := r.copiedSources(t, r.sid, ctxN(1)); !slices.Equal(copied, []uint64{r.m1}) {
					t.Fatalf("B copied %v with no alert, past a record no read returns at %d", copied, r.f)
				}
				if ctx.Err() != nil {
					t.Fatalf("B raised no alert within %v of its start on the record at %d that no read returns", alertBound, r.f)
				}
				testwait.Pause(100 * time.Millisecond)
			}
			if copied := r.copiedSources(t, r.sid, ctxN(1)); !slices.Equal(copied, []uint64{r.m1}) {
				t.Fatalf("at B's alert the mailbox holds copies of %v, want m1's alone (%d)", copied, r.m1)
			}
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
