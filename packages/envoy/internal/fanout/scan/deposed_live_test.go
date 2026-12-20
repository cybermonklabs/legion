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
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
// at the rewrite and made again, one a failed load answers with no message is read again once the
// stream's index lists the key (dl15), and a state read that answers no message before the witness
// is made again. Replica A's owner registers context 1 following alpha and checkpoints it; B's
// proxy records A's checkpoint read then; A registers context 2 following alpha, context 1
// unfollows alpha, A registers context 3 and retires it, and applies an authority change admitting
// acme/widgets. A checkpoints all of it and crashes. A GitHub source is stored before B's first
// authority pass can replace that authority. B takes over with its first reads answered as the row
// says and copies that source into context 2: its current authority survived the takeover, as did
// the follows, unfollow and retirement. Its checkpoint starts no lower than A's last.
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
			contexts := map[string]*fanouttest.HeadContext{}
			for _, n := range []string{ctxN(1), ctxN(2), ctxN(3)} {
				contexts[n] = w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, n)...)
			}
			bConn, bProxy := w.rig.ConnectFanout(t, 1)
			aCfg := w.config("replica-a", unbounded)
			aCfg.Authority.PassEvery = time.Hour
			a := w.startArm(t, 0, aCfg)
			w.awaitOwned(t, a.Arm, "replica A to own the partition")
			w.awaitCheckpoint(t, 0, contexts[ctxN(1)].Register(alpha))
			w.awaitMarker(t, sid, ctxN(1))

			checkpointRead := fanouttest.LastRead(fanouttest.StateSubject(store.CheckpointKey(0)))
			recorded := bProxy.RecordAnswers(fanouttest.MessageGet(fanouttest.StateStream), checkpointRead)
			request(t, bConn, fanouttest.MessageGet(fanouttest.StateStream), checkpointRead)
			older := recorded.Answers()[0]

			contexts[ctxN(2)].Register(alpha, "notifications.github.acme.widgets.>")
			contexts[ctxN(1)].Unfollow(alpha)
			contexts[ctxN(3)].Register(alpha)
			w.awaitCheckpoint(t, 0, contexts[ctxN(3)].Retire())
			w.awaitMarker(t, sid, ctxN(2))
			subject, err := native.RepositoryAuthoritySubject("acme", "widgets")
			if err != nil {
				t.Fatalf("the repository authority subject: %v", err)
			}
			change, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{
				Owner: "acme", Repo: "widgets", Projects: []string{project},
			})
			if err != nil {
				t.Fatalf("encode the authority change: %v", err)
			}
			w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: change})
			pass, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{
				Projects: []listenerwire.CatchupPassProject{{Project: project, Outcome: listenerwire.CatchupPassSucceeded}},
			})
			if err != nil {
				t.Fatalf("encode the authority pass: %v", err)
			}
			w.awaitCheckpoint(t, 0, w.publish(t, w.writer, &natsgo.Msg{Subject: native.AuthorityPassSubject, Data: pass}))
			committed := w.checkpoint(t, 0)
			state := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream,
				fanouttest.StateSubject("context."+sid+"."+contextOf(t, sid, ctxN(2))))
			a.crash(t)
			github := w.topic(t, "notifications.github.acme.widgets.pr")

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
			cfg.Authority.PassEvery = time.Hour
			b := w.startArmOn(t, bConn, bProxy, cfg)
			w.awaitOwned(t, b.Arm, "replica B to take the partition over")
			for _, r := range replaced {
				fanouttest.RequireReplaced(t, "B's takeover read", r)
			}
			if got := w.checkpoint(t, 0); got < committed {
				t.Fatalf("B's activation committed the checkpoint at %d, below A's last, %d", got, committed)
			}
			s := w.topic(t, alpha)
			m1, m2 := w.directMail(t, sid), w.directMail(t, sid)
			testwait.Until(t, "B to decide the GitHub source and the later direct message", func() ([]uint64, bool) {
				got := w.copiedSources(t, sid, ctxN(2))
				return got, slices.Contains(got, m2)
			})
			w.requireCopies(t, "after B decided the source under its recovered authority", sid, ctxN(2), github, s, m1, m2)
			w.awaitCopies(t, "after B's takeover", sid, ctxN(1), m1, m2)
			w.requireCopies(t, "after B's takeover, in the retired context", sid, ctxN(3))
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
// the partition over and copies a direct message within 120 s of A's crash, and its owner key, at
// the term above any A wrote, stands beside a checkpoint.
func TestAFirstOwnerCrashedAroundItsOwnerKeysCreationIsTakenOver(t *testing.T) {
	for _, row := range []struct {
		name, subject string
		term          uint64
	}{
		{"before the owner key's creation", fanouttest.StateSubject(store.CheckpointKey(0)), 1},
		{"during the owner key's creation", fanouttest.StateSubject(store.OwnerKey(0)), 1},
		{"after the owner key's creation", native.CopyFenceSubject(0), 2},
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
			by := time.Now().Add(fanouttest.RetryBound)

			b := w.startArm(t, 1, w.config("replica-b", unbounded))
			awaitBy(t, by, "replica B to take the partition over", func() bool { return slices.Equal(b.Owned(), []uint32{0}) })
			mail := w.directMail(t, sid)
			awaitBy(t, by, "B's copy of a direct message", func() bool {
				return slices.Equal(w.copiedSources(t, sid, ctxN(1)), []uint64{mail})
			})
			w.requireOwnerKeyBesideCheckpoint(t, 0, row.term)
		})
	}
}

// awaitBy waits until holds, failing the test where it does not hold by deadline.
func awaitBy(t *testing.T, deadline time.Time, what string, holds func() bool) {
	t.Helper()
	for !holds() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen by %v", what, deadline.Format(time.RFC3339Nano))
		}
		testwait.Pause(100 * time.Millisecond)
	}
}

// requireOwnerKeyBesideCheckpoint fails the test unless partition's owner key holds term and its
// checkpoint key holds a checkpoint, each read at envoy_fanout's leader.
func (w *world) requireOwnerKeyBesideCheckpoint(t *testing.T, partition uint32, term uint64) {
	t.Helper()
	leader := w.ops.Leader(fanouttest.StateStream)
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](fanouttest.LastOn(t, leader, fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(partition))).Data)
	if err != nil || owner.Term != term {
		t.Fatalf("partition %d's owner key holds %+v, %v; want term %d", partition, owner, err, term)
	}
	if _, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](fanouttest.LastOn(t, leader, fanouttest.StateStream, fanouttest.StateSubject(store.CheckpointKey(partition))).Data); err != nil {
		t.Fatalf("partition %d's checkpoint beside its owner key at term %d: %v", partition, term, err)
	}
}

// (dl14) A restore of envoy_fanout from a snapshot taken before the partition's first acquisition
// takes its owner key and its checkpoint away together, while both fences keep the term of the
// acquisition after it. The next acquisition finds no owner key, so it creates the owner key and
// the initial checkpoint again, in one batch, at a term above every fence it reads: a checkpoint
// it left out would leave its takeover's checkpoint read undecided for ever. envoy_fanout is
// snapshotted before replica A acquires the partition at term 1 and copies a direct message; A
// drains, and envoy_fanout is restored from the snapshot. Replica B acquires the partition at term
// 2, above A's fences, with a checkpoint beside its owner key, and copies a second direct message,
// within 120 s of the restore.
func TestAStateBucketRestoredFromBeforeTheFirstAcquisitionIsAcquiredAboveEveryFence(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_restore", 0)
	w.register(t, sid, ctxN(1), alpha)
	snap, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(fanouttest.StateStream), fanouttest.StateStream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", fanouttest.StateStream, err)
	}
	a := w.startArm(t, 0, w.config("replica-a", unbounded))
	w.awaitOwned(t, a.Arm, "replica A to own the partition")
	m1 := w.directMail(t, sid)
	w.awaitCopies(t, "A's copy", sid, ctxN(1), m1)
	a.drain(t)

	restoreStream(t, w.ops, fanouttest.StateStream, snap)
	by := time.Now().Add(fanouttest.RetryBound)
	b := w.startArm(t, 1, w.config("replica-b", unbounded))
	awaitBy(t, by, "replica B to acquire the partition", func() bool { return slices.Equal(b.Owned(), []uint32{0}) })
	m2 := w.directMail(t, sid)
	awaitBy(t, by, "B's copy of a direct message", func() bool {
		return slices.Equal(w.copiedSources(t, sid, ctxN(1)), []uint64{m1, m2})
	})
	w.requireOwnerKeyBesideCheckpoint(t, 0, 2)
}

// restoreStream deletes stream and restores it from snap, as the operator, and waits until each of
// its three copies is current.
func restoreStream(t *testing.T, ops fanouttest.Operators, stream string, snap testnats.StreamSnapshot) {
	t.Helper()
	if err := ops.JetStream(stream).DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s before its restore: %v", stream, err)
	}
	if err := testnats.RestoreStream(testnats.Context(t), ops.Conn(stream), stream, snap); err != nil {
		t.Fatalf("restore %s: %v", stream, err)
	}
	js, err := ops.Conn(stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, js, stream, 3)
}

// takeoverRig is partition 0 owned by replica A, which registered contexts 1 and 2 of a session,
// following alpha, and committed a checkpoint through both; replica B's connection runs through
// bProxy, whose answers a row sets before B starts.
type takeoverRig struct {
	*world
	sid       string
	a         *replica
	committed uint64
	// state is the message of context 2's state in envoy_fanout.
	state  bus.SubjectMessage
	bConn  *natsgo.Conn
	bProxy *testnats.Proxy
	logs   logtest.Recorder
}

func startTakeoverRig(t *testing.T) *takeoverRig {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{})
	r := &takeoverRig{world: w, sid: w.sessionIn(t, "ses_absent", 0)}
	r.bConn, r.bProxy = w.rig.ConnectFanout(t, 1)
	r.a = w.startArm(t, 0, w.config("replica-a", unbounded))
	w.awaitOwned(t, r.a.Arm, "replica A to own the partition")
	w.register(t, r.sid, ctxN(1), alpha)
	w.awaitCheckpoint(t, 0, w.register(t, r.sid, ctxN(2), alpha))
	w.awaitMarker(t, r.sid, ctxN(2))
	r.committed = w.checkpoint(t, 0)
	r.state = fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, r.contextSubject(t))
	return r
}

// contextSubject is the subject of context 2's state in envoy_fanout.
func (r *takeoverRig) contextSubject(t *testing.T) string {
	return fanouttest.StateSubject(r.contextKey(t))
}

// contextKey is the key of context 2's state in envoy_fanout.
func (r *takeoverRig) contextKey(t *testing.T) string {
	return "context." + r.sid + "." + contextOf(t, r.sid, ctxN(2))
}

// skipContext has B's state scan read pass over context 2's state, as a reader passes over a
// stored record it cannot load: the read that returns it is answered with the message after it,
// n times. A has crashed.
func (r *takeoverRig) skipContext(t *testing.T, n int) *testnats.ReplacedAnswers {
	t.Helper()
	after := fanouttest.NextRead(r.state.Sequence+1, fanouttest.StateSubject(">"))
	recorded := r.bProxy.RecordAnswers(fanouttest.MessageGet(fanouttest.StateStream), after)
	request(t, r.bConn, fanouttest.MessageGet(fanouttest.StateStream), after)
	read := fanouttest.StateReadOf(t, r.ops.Leader(fanouttest.StateStream), r.state.Sequence, store.OwnerKey(0), store.CheckpointKey(0))
	return r.bProxy.StaleAnswers(fanouttest.MessageGet(fanouttest.StateStream), read, n, recorded.Answers()[0])
}

// startB starts replica B on the rig's connection, logging into the rig's logs.
func (r *takeoverRig) startB(t *testing.T) *replica {
	t.Helper()
	cfg := r.config("replica-b", unbounded)
	cfg.Logger = slog.New(&r.logs)
	return r.startArmOn(t, r.bConn, r.bProxy, cfg)
}

// requireCopiedToBoth fails the test unless B took the partition over from A's checkpoint and
// copies a direct message into both contexts.
func (r *takeoverRig) requireCopiedToBoth(t *testing.T, b *replica) {
	t.Helper()
	r.awaitOwned(t, b.Arm, "replica B to take the partition over")
	if got := r.checkpoint(t, 0); got < r.committed {
		t.Fatalf("B's activation committed the checkpoint at %d, below A's last, %d", got, r.committed)
	}
	mail := r.directMail(t, r.sid)
	r.awaitCheckpoint(t, 0, mail)
	r.requireCopies(t, "after B's checkpoint covered the source", r.sid, ctxN(1), mail)
	r.requireCopies(t, "after B's checkpoint covered the source", r.sid, ctxN(2), mail)
}

// requireAHolds fails the test unless replica A still owns the partition at term 1 once B's arm
// has read the partition's liveness key through bReads at least reads times, and B owns nothing.
func (r *takeoverRig) requireAHolds(t *testing.T, b *replica, bReads *testnats.ReplacedAnswers, reads int) {
	t.Helper()
	testwait.Until(t, "B's arm to read the partition's liveness again, or to take the partition", func() (int, bool) {
		return bReads.Requests(), bReads.Requests() >= reads || len(b.Owned()) > 0
	})
	if owned := b.Owned(); len(owned) != 0 {
		t.Fatalf("B took partitions %v from the live owner A", owned)
	}
	r.requireOwnerKeyBesideCheckpoint(t, 0, 1)
	if owned := r.a.Owned(); !slices.Equal(owned, []uint32{0}) {
		t.Fatalf("A owns %v, want partition 0 still", owned)
	}
}

// (dl15) A takeover's checkpoint read, the liveness read before a replica contends and the
// takeover's state scan each meet a stored key that answers not found once and reads whole after:
// one "not found" is never taken as absence. B checks the key against the stream's per-subject
// index (STREAM.INFO with the key's subject as its filter), reads it again and acts on the record;
// its state scan reads by key each key the index lists that the scan did not return. With the
// checkpoint read answered not found once, B reads the index and takes the partition over from
// A's checkpoint; with its scan passing over context 2's state, B reads that key and copies into
// both contexts; with its round's read of the liveness key and its acquisition's read of it again
// answered not found while A lives, B reads the key's index and the key once more, sees A live,
// writes nothing, and A keeps the partition at its term.
func TestATakeoverReadOfAKeyThatAnswersNotFoundOnceReadsItAgain(t *testing.T) {
	t.Run("the checkpoint read", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		checkpoint := fanouttest.StateSubject(store.CheckpointKey(0))
		missing := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), fanouttest.LastRead(checkpoint), 1)
		index := r.bProxy.RecordAnswers(fanouttest.StreamInfo(fanouttest.StateStream), fanouttest.IndexRead(checkpoint))
		r.requireCopiedToBoth(t, r.startB(t))
		fanouttest.RequireReplaced(t, "B's checkpoint read", missing)
		if len(index.Answers()) == 0 {
			t.Fatal("B read no index of its checkpoint key after the read that answered not found")
		}
	})
	t.Run("the state scan", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		skipped := r.skipContext(t, 1)
		r.requireCopiedToBoth(t, r.startB(t))
		fanouttest.RequireReplaced(t, "B's state scan's read of context 2's state", skipped)
	})
	t.Run("the liveness read", func(t *testing.T) {
		r := startTakeoverRig(t)
		reads := r.bProxy.NoMessageAnswers(t, fanouttest.DirectLastGet(fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(0))), "", 2)
		b := r.startB(t)
		fanouttest.RequireReplaced(t, "B's liveness reads", reads)
		r.requireAHolds(t, b, reads, 4)
		if fanouttest.UnavailableKeyAlert(r.logs.Records(), fanouttest.LivenessStream, store.LivenessKey(0)) {
			t.Fatal("B alerted on the liveness key its read again returned")
		}
	})
}

// (dl15) A key the stream's index lists that reads as not found again stops the step that needs
// it with an alert, an Error log naming the stream and the key (store.ErrKeyUnavailable), and
// nothing is decided on its absence; once it reads whole the step is taken again. With B's
// checkpoint reads answered not found, B alerts on checkpoint.0 of KV_envoy_fanout and takes
// nothing over; with its scan passing over context 2's state and that key's reads answered not
// found, B alerts on that key and takes nothing over; once the answers end, B takes the partition
// over and copies into both contexts. With B's liveness reads of a live A's key answered not found,
// B alerts on key 0 of KV_envoy_fanout_liveness and contends for nothing.
func TestAKeyTheIndexListsThatReadsAsNotFoundAgainStopsTheStepWithAnAlert(t *testing.T) {
	t.Run("the checkpoint read", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		missing := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream),
			fanouttest.LastRead(fanouttest.StateSubject(store.CheckpointKey(0))), testnats.UntilReleased)
		b := r.startB(t)
		r.awaitAlert(t, b, fanouttest.StateStream, store.CheckpointKey(0))
		missing.Release()
		r.requireCopiedToBoth(t, b)
	})
	t.Run("the state scan", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		skipped := r.skipContext(t, testnats.UntilReleased)
		missing := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), fanouttest.LastRead(r.contextSubject(t)), testnats.UntilReleased)
		b := r.startB(t)
		r.awaitAlert(t, b, fanouttest.StateStream, r.contextKey(t))
		skipped.Release()
		missing.Release()
		r.requireCopiedToBoth(t, b)
	})
	t.Run("the liveness read", func(t *testing.T) {
		r := startTakeoverRig(t)
		subject := fanouttest.LivenessSubject(store.LivenessKey(0))
		reads := r.bProxy.NoMessageAnswers(t, fanouttest.DirectLastGet(fanouttest.LivenessStream, subject), "", testnats.UntilReleased)
		r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.LivenessStream), fanouttest.LastRead(subject), testnats.UntilReleased)
		b := r.startB(t)
		r.awaitAlert(t, b, fanouttest.LivenessStream, store.LivenessKey(0))
		r.requireAHolds(t, b, reads, reads.Requests()+2)
	})
}

// awaitAlert waits until B alerts that key of stream reads as not found while the index lists it,
// and fails the test where B owns a partition by then.
func (r *takeoverRig) awaitAlert(t *testing.T, b *replica, stream, key string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("B to alert that %s of %s is unavailable", key, stream), func() (int, bool) {
		return len(r.logs.Records()), fanouttest.UnavailableKeyAlert(r.logs.Records(), stream, key)
	})
	if owned := b.Owned(); len(owned) != 0 {
		t.Fatalf("B owns %v while %s of %s reads as not found", owned, key, stream)
	}
}

// openingReadsWait bounds the transport wait while the replica's clock is stopped. A sleep before
// the opening reads cannot finish; transport deadlines still use the test's wall-clock deadline.
const openingReadsWait = 10 * time.Second

// (dl21) A contender sends its opening reads as soon as its liveness read finds the key gone.
// The replica's clock stays stopped, so a wait before those reads cannot finish. Holding the
// subject-index request also checks that the owner-key and fence reads go out before its answer,
// and that no owner-key or checkpoint write precedes the absence check.
func TestAContenderSendsItsOpeningReadsAtOnceWithItsLivenessCheck(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 1)
	liveness := fanouttest.LivenessSubject(store.LivenessKey(0))
	read := fanouttest.DirectLastGet(fanouttest.LivenessStream, liveness)
	first := proxy.Withhold(read, "")
	index := proxy.Withhold(fanouttest.StreamInfo(fanouttest.LivenessStream), fanouttest.IndexRead(liveness))
	cfg := w.config("replica-b", unbounded)
	cfg.Clock = clocktest.TimeoutsAtGiveUp(t, clocktest.New(time.Now()))
	b := w.startArmOn(t, conn, proxy, cfg)
	testwait.Receive(t, "B's first read of the liveness key", first.Held())
	proxy.TakeSubjects(t)
	first.Release()
	if _, ok := testwait.Within(index.Held(), openingReadsWait); !ok {
		t.Fatalf("B sent no read of the liveness key's index within %v of its first read of the key: it waits before its opening reads", openingReadsWait)
	}
	fanouttest.RequireTogether(t, proxy,
		[]string{read, fanouttest.DirectLastGet(fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(0))), fanouttest.MessageGet(bus.Stream)},
		fanouttest.StateSubject(store.OwnerKey(0)), fanouttest.StateSubject(store.CheckpointKey(0)))
	index.Release()
	w.awaitOwned(t, b.Arm, "replica B to acquire the partition")
}

func TestAContenderStartsEveryFreePartitionTogether(t *testing.T) {
	const partitions = 4
	w := startWorld(t, partitions, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 1)
	var indexes [partitions]*testnats.Withheld
	for p := range uint32(partitions) {
		indexes[p] = proxy.Withhold(fanouttest.StreamInfo(fanouttest.LivenessStream),
			fanouttest.IndexRead(fanouttest.LivenessSubject(store.LivenessKey(p))))
	}
	b := w.startArmOn(t, conn, proxy, w.config("replica-b", unbounded))
	for p, index := range indexes {
		if _, ok := testwait.Within(index.Held(), openingReadsWait); !ok {
			t.Fatalf("partition %d's acquisition sent no opening index read while the others wait: free partitions must start together", p)
		}
	}
	if owned := b.Owned(); len(owned) != 0 {
		t.Fatalf("B owns %v before its held absence checks answer", owned)
	}
	for _, index := range indexes {
		index.Release()
	}
	w.awaitOwned(t, b.Arm, "B to acquire all four free partitions")
}

// (dl20) An owner that drains deletes its liveness key, and the bucket keeps the delete marker for
// the key's age, so the stream's index lists the key while every read of it through the bucket
// answers not found. A contender that finds the key gone reads the index, finds it listed, reads
// the key's last message again and finds the delete marker: the key is absent, and it contends
// with no alert. Replica A owns the partition and drains; replica B reads the marker again, takes
// the partition over, and alerts on nothing.
func TestADrainedOwnersDeletedLivenessKeyIsAbsentWithNoAlert(t *testing.T) {
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{})
			a := w.startArm(t, 0, w.config("replica-a", unbounded))
			w.awaitOwned(t, a.Arm, "replica A to own the partition")
			a.drain(t)
			key := store.LivenessKey(0)
			subject := fanouttest.LivenessSubject(key)
			if operation == "PURGE" {
				bucket, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(testnats.Context(t), "envoy_fanout_liveness")
				if err != nil {
					t.Fatalf("open the liveness bucket: %v", err)
				}
				if err := bucket.Purge(testnats.Context(t), key); err != nil {
					t.Fatalf("purge the drained owner's liveness key: %v", err)
				}
			}
			marker := fanouttest.LastOn(t, w.ops.Leader(fanouttest.LivenessStream), fanouttest.LivenessStream, subject)
			if got := natsgo.Header(marker.Header).Get("KV-Operation"); got != operation {
				t.Fatalf("the drained owner's key holds operation %q, want %s", got, operation)
			}
			conn, proxy := w.rig.ConnectFanout(t, 1)
			again := proxy.RecordAnswers(fanouttest.MessageGet(fanouttest.LivenessStream), fanouttest.LastRead(subject))
			var logs logtest.Recorder
			cfg := w.config("replica-b", unbounded)
			cfg.Logger = slog.New(&logs)
			b := w.startArmOn(t, conn, proxy, cfg)
			testwait.Until(t, "B to take the partition or alert on its liveness marker", func() ([]uint32, bool) {
				owned := b.Owned()
				return owned, len(owned) != 0 || fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.LivenessStream, key)
			})
			if len(again.Answers()) == 0 {
				t.Fatal("B took the partition over with no leader read of its liveness marker: the marker aged out first")
			}
			if fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.LivenessStream, key) {
				t.Fatal("B alerted on the drained owner's liveness marker")
			}
			if owned := b.Owned(); !slices.Equal(owned, []uint32{0}) {
				t.Fatalf("B owns %v after reading the drained owner's liveness marker, want partition 0", owned)
			}
		})
	}
}
