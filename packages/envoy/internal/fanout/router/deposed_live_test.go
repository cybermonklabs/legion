//go:build natslive

package router_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// startArmOn runs cfg's arm on conn, a connection through proxy whose answers the test set before
// the arm sends anything, until the test ends or it crashes.
func (w *world) startArmOn(t *testing.T, conn *natsgo.Conn, proxy *testnats.Proxy, cfg router.Config) (*router.Arm, *running) {
	t.Helper()
	arm, err := router.New(conn, w.pinnedThrough(t, proxy, cfg))
	if err != nil {
		t.Fatalf("the arm of %s: %v", cfg.Holder, err)
	}
	t.Cleanup(func() { _ = arm.Drain(context.Background()) })
	r := start(t, "the arm of "+cfg.Holder, conn, arm.Drain, arm.Run)
	r.proxy = proxy
	return arm, r
}

// awaitAll waits until arm runs the router and every partition of the world.
func (w *world) awaitAll(t *testing.T, arm *router.Arm, what string) {
	t.Helper()
	want := make([]uint32, w.partitions)
	for p := range want {
		want[p] = uint32(p)
	}
	testwait.Until(t, what, func() (string, bool) {
		owned := arm.Owned()
		return fmt.Sprintf("routing %t, partitions %v", arm.Routing(), owned), arm.Routing() && slices.Equal(owned, want)
	})
}

// request sends body on subject through conn and returns once the server answered it.
func request(t *testing.T, conn *natsgo.Conn, subject, body string) {
	t.Helper()
	if _, err := conn.RequestWithContext(testnats.Context(t), subject, []byte(body)); err != nil {
		t.Fatalf("request %s on %s: %v", body, subject, err)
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

// requireOwnerKeyBesideCheckpoint fails the test unless partition's owner key,
// listenerwire.RouterSlot for the router's, holds term and its checkpoint key holds a checkpoint,
// each read at envoy_fanout's leader.
func (w *world) requireOwnerKeyBesideCheckpoint(t *testing.T, partition uint32, term uint64) {
	t.Helper()
	leader := w.ops.Leader(fanouttest.StateStream)
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](fanouttest.LastOn(t, leader, fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(partition))).Data)
	if err != nil || owner.Term != term {
		t.Fatalf("the owner key %s holds %+v, %v; want term %d", store.OwnerKey(partition), owner, err, term)
	}
	if _, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](fanouttest.LastOn(t, leader, fanouttest.StateStream, fanouttest.StateSubject(listenerwire.CheckpointKey(partition))).Data); err != nil {
		t.Fatalf("the checkpoint %s beside its owner key at term %d: %v", listenerwire.CheckpointKey(partition), term, err)
	}
}

// shortLivenessAge is the liveness bucket's age in a test whose replica takes a slot once a crashed
// or stopped owner's key ages out. Its owners renew in the proportion of store.LivenessEvery to the
// fixed 7 s age (fanouttest.Options.LivenessEvery), each 1.14 s, so a renewal may land up to 2.86 s
// late, well past fanouttest.RenewalSlack, and the key still holds.
const shortLivenessAge = 4 * time.Second

// shortCheckpointEvery is the checkpoint interval of a replica whose commits a test waits for, or
// whose router's pull a crash waits out: a router's pull waits until its next commit is due.
const shortCheckpointEvery = 250 * time.Millisecond

// (dl1) At its takeover the router rewrites its checkpoint unchanged under the sequence it read,
// so the acknowledgement witnesses the read, and reads the context states until an answer returns
// that witnessed message, as a partition's owner does: a checkpoint read a deposed leader answers
// with an older checkpoint is refused at the rewrite and made again, one a failed load answers with
// no message is read again once the stream's index lists the key (dl15), and a context-state read
// that answers no message before the witness is made again. Replica A runs the router and the
// partition: context 1 of a session registers following alpha and the router checkpoints past it;
// B's proxy records A's router-checkpoint read then; context 2 registers following alpha, context 1
// unfollows alpha, context 3 registers and retires, and the partition applies an authority change
// admitting acme/widgets. A checkpoints all of it and crashes. A GitHub source is stored before B's
// first authority pass can replace that authority. B takes the router and partition over with its
// first reads answered as the row says and copies that source into context 2: its current authority
// survived the takeover, as did the follows, unfollow and retirement. Its router checkpoint starts
// no lower than A's last.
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
			w := startWorld(t, 1, fanouttest.Options{LivenessAge: shortLivenessAge})
			sid := w.sessionIn(t, "ses_witness", 0)
			contexts := map[string]*fanouttest.HeadContext{}
			for _, n := range []string{ctxN(1), ctxN(2), ctxN(3)} {
				contexts[n] = w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, n)...)
			}
			bConn, bProxy := w.rig.ConnectFanout(t, 1)
			aCfg := w.config("replica-a")
			aCfg.Authority.PassEvery = time.Hour
			aCfg.CheckpointEvery = shortCheckpointEvery
			armA, a := w.startArm(t, 0, aCfg)
			w.awaitAll(t, armA, "replica A to run the router and the partition")
			w.awaitCheckpoint(t, listenerwire.RouterSlot, contexts[ctxN(1)].Register(alpha))
			w.awaitMarker(t, sid, ctxN(1))

			checkpointRead := fanouttest.LastRead(fanouttest.StateSubject(listenerwire.CheckpointKey(listenerwire.RouterSlot)))
			recorded := bProxy.RecordAnswers(fanouttest.MessageGet(fanouttest.StateStream), checkpointRead)
			request(t, bConn, fanouttest.MessageGet(fanouttest.StateStream), checkpointRead)
			older := recorded.Answers()[0]

			contexts[ctxN(2)].Register(alpha, "notifications.github.acme.widgets.>")
			contexts[ctxN(1)].Unfollow(alpha)
			contexts[ctxN(3)].Register(alpha)
			retired := contexts[ctxN(3)].Retire()
			w.awaitCheckpoint(t, 0, retired)
			w.awaitCheckpoint(t, listenerwire.RouterSlot, retired)
			w.awaitMarker(t, sid, ctxN(2))
			subject, err := native.RepositoryAuthoritySubject("acme", "widgets")
			if err != nil {
				t.Fatalf("the repository authority subject: %v", err)
			}
			change, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{
				Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "widgets", Projects: []string{project}}},
			})
			if err != nil {
				t.Fatalf("encode the authority change: %v", err)
			}
			changed := w.publish(t, &natsgo.Msg{Subject: subject, Data: change})
			index, err := listenerwire.EncodeCatchup(listenerwire.CatchupAuthorityIndex{
				Keys: []listenerwire.CatchupAuthorityIndexKey{{Key: "acme.widgets", Seq: changed}},
			})
			if err != nil {
				t.Fatalf("encode the authority index: %v", err)
			}
			pass, err := listenerwire.EncodeCatchup(fanouttest.NamedPass(t, w.ops, listenerwire.CatchupPassRecord{
				AuthorityIndexSeq: w.publish(t, &natsgo.Msg{Subject: native.AuthorityIndexSubject, Data: index}),
				Projects:          []listenerwire.CatchupPassProject{{Project: project, Outcome: listenerwire.CatchupPassSucceeded}},
			}))
			if err != nil {
				t.Fatalf("encode the authority pass: %v", err)
			}
			passed := w.publish(t, &natsgo.Msg{Subject: native.AuthorityPassSubject, Data: pass})
			w.awaitCheckpoint(t, 0, passed)
			w.awaitCheckpoint(t, listenerwire.RouterSlot, passed)
			committed := w.checkpointOf(t, listenerwire.RouterSlot)
			state := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream,
				fanouttest.StateSubject(store.RoutingPrefix+sid+"."+contextOf(t, sid, ctxN(2))))
			a.crash(t)
			githubSubject := "notifications.github.acme.widgets.pr"
			github := w.publish(t, &natsgo.Msg{Subject: githubSubject, Data: fanouttest.GitHubEvent(t, githubSubject, fanouttest.RepositoryPayload("acme/widgets"))})

			var replaced []*testnats.ReplacedAnswers
			if row.staleState {
				replaced = append(replaced, bProxy.NoMessageAnswers(t, "$JS.API.DIRECT.GET."+fanouttest.StateStream, state.Subject, 1))
			}
			if row.staleCheckpt {
				replaced = append(replaced, bProxy.StaleAnswers(fanouttest.MessageGet(fanouttest.StateStream), checkpointRead, 1, older))
			}
			if row.failedCheckpoint {
				replaced = append(replaced, bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), checkpointRead, 1))
			}
			cfg := w.config("replica-b")
			cfg.CheckpointEvery = time.Hour
			cfg.Authority.PassEvery = time.Hour
			armB, _ := w.startArmOn(t, bConn, bProxy, cfg)
			w.awaitAll(t, armB, "replica B to take the router and the partition over")
			for _, r := range replaced {
				fanouttest.RequireReplaced(t, "B's router's takeover read", r)
			}
			if got := w.checkpointOf(t, listenerwire.RouterSlot); got < committed {
				t.Fatalf("B's router committed the checkpoint at %d, below A's last, %d", got, committed)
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

// (dl3) A routed owner reads each routed source at ENVOY_NOTIFICATIONS' leader, and the router
// routed it from a delivery, so the stream committed it: a read that answers no message, as a
// deposed leader or a failed load answers it, decides nothing, and the owner leaves the route
// unanswered for the router to send again, where an owner that took it for a source the stream no
// longer holds would pass over it and answer it copied. Replica A runs the router and the
// partition, and has routed and acknowledged every source; the owner's first read of the next
// source, a routed direct message m1, answers no message, and so does the client's read again
// (bus.ErrUnreadableSubject); the router routes m1 again, the owner reads it again, and the
// session's mailbox holds m1 and a later direct message m2, each once and in order.
func TestARoutedSourceReadThatAnswersNoMessageIsRoutedAgain(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_routed", 0)
	w.register(t, sid, ctxN(1), alpha)
	cfg := w.config("replica-a")
	cfg.Authority.PassEvery = time.Hour
	armA, a := w.startArm(t, 0, cfg)
	w.awaitAll(t, armA, "replica A to run the router and the partition")
	w.awaitMarker(t, sid, ctxN(1))

	stream, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	last := stream.CachedInfo().State.LastSeq
	w.awaitAckFloor(t, last)
	missing := a.proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(last+1, ">"), 2)
	m1 := w.directMail(t, sid)
	if m1 != last+1 {
		t.Fatalf("m1 is at %d, want it the next source after %d", m1, last)
	}
	fanouttest.RequireReplaced(t, "the owner's read of the routed m1", missing)
	m2 := w.directMail(t, sid)
	testwait.Until(t, "the copy of m2", func() ([]uint64, bool) {
		got := w.copiedSources(t, sid, ctxN(1))
		return got, slices.Contains(got, m2)
	})
	w.requireCopies(t, "after the read of m1 that answered no message", sid, ctxN(1), m1, m2)
	if n := missing.Requests(); n < 3 {
		t.Fatalf("the owner read m1 %d times, want it read again once the router routed it again", n)
	}
}

// (dl14) The router slot's and the partition's first owners each create their owner key in one
// atomic batch with the initial checkpoint (store.Contender.TakeOwnerKey), so a later term that finds
// an owner key finds a checkpoint beside it. Replica A, the first contender, crashes before that
// batch of the router slot or of the partition reaches the stream (its checkpoint message held
// back), during it (its commit held back after the checkpoint message reached the stream), or after
// it (its copy fence's install held back); in each row replica B takes the router and the partition
// over and copies a direct message within 120 s of A's crash, and the owner key A was creating
// stands, at the term above any A wrote, beside a checkpoint.
func TestAFirstOwnerCrashedAroundItsOwnerKeysCreationIsTakenOver(t *testing.T) {
	for _, slot := range []struct {
		name      string
		partition uint32
		fence     string
	}{
		{"the router", listenerwire.RouterSlot, native.CopyFencePrefix + "router"},
		{"the partition", 0, native.CopyFenceSubject(0)},
	} {
		for _, row := range []struct {
			name, subject string
			term          uint64
		}{
			{"before the owner key's creation", fanouttest.StateSubject(listenerwire.CheckpointKey(slot.partition)), 1},
			{"during the owner key's creation", fanouttest.StateSubject(store.OwnerKey(slot.partition)), 1},
			{"after the owner key's creation", slot.fence, 2},
		} {
			t.Run(slot.name+" "+row.name, func(t *testing.T) {
				w := startWorld(t, 1, fanouttest.Options{})
				sid := w.sessionIn(t, "ses_first", 0)
				w.register(t, sid, ctxN(1), alpha)
				aConn, aProxy := w.rig.ConnectFanout(t, 0)
				held := aProxy.Withhold(row.subject, "")
				_, a := w.startArmOn(t, aConn, aProxy, w.config("replica-a"))
				testwait.Receive(t, "A's write to be held back", held.Held())
				a.crash(t)
				by := time.Now().Add(fanouttest.RetryBound)

				bCfg := w.config("replica-b")
				bCfg.CheckpointEvery = shortCheckpointEvery
				armB, _ := w.startArm(t, 1, bCfg)
				awaitBy(t, by, "replica B to take the router and the partition over", func() bool {
					return armB.Routing() && slices.Equal(armB.Owned(), []uint32{0})
				})
				mail := w.directMail(t, sid)
				awaitBy(t, by, "B's copy of a direct message", func() bool {
					return slices.Equal(w.copiedSources(t, sid, ctxN(1)), []uint64{mail})
				})
				w.requireOwnerKeyBesideCheckpoint(t, slot.partition, row.term)
			})
		}
	}
}

// (dl14) A restore of envoy_fanout from a snapshot taken before the first acquisitions takes the
// owner keys and checkpoints of the router slot and of the partition away together, while the
// fences keep the term of the acquisition after it. The next acquisitions find no owner key, so
// each creates its owner key and initial checkpoint again, in one batch, at a term above every
// fence it reads. envoy_fanout is snapshotted before replica A runs the router and the partition at
// term 1 and copies a direct message; A drains, and envoy_fanout is restored from the snapshot.
// Replica B takes both at term 2, each owner key beside a checkpoint, and copies a second direct
// message, within 120 s of the restore.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAStateBucketRestoredFromBeforeTheFirstAcquisitionIsAcquiredAboveEveryFence(t *testing.T) {
	w := startWorld(t, 1, snapshotWorld)
	sid := w.sessionIn(t, "ses_restore", 0)
	w.register(t, sid, ctxN(1), alpha)
	snap, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(fanouttest.StateStream), fanouttest.StateStream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", fanouttest.StateStream, err)
	}
	armA, a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitAll(t, armA, "replica A to run the router and the partition")
	m1 := w.directMail(t, sid)
	w.awaitCopies(t, "A's copy", sid, ctxN(1), m1)
	a.drained(t)

	if err := w.ops.JetStream(fanouttest.StateStream).DeleteStream(testnats.Context(t), fanouttest.StateStream); err != nil {
		t.Fatalf("delete %s before its restore: %v", fanouttest.StateStream, err)
	}
	if err := testnats.RestoreStream(testnats.Context(t), w.ops.Conn(fanouttest.StateStream), fanouttest.StateStream, snap); err != nil {
		t.Fatalf("restore %s: %v", fanouttest.StateStream, err)
	}
	js, err := w.ops.Conn(fanouttest.StateStream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, js, fanouttest.StateStream, 3)

	by := time.Now().Add(fanouttest.RetryBound)
	armB, _ := w.startArm(t, 1, w.config("replica-b"))
	awaitBy(t, by, "replica B to take the router and the partition", func() bool {
		return armB.Routing() && slices.Equal(armB.Owned(), []uint32{0})
	})
	m2 := w.directMail(t, sid)
	awaitBy(t, by, "B's copy of a direct message", func() bool {
		return slices.Equal(w.copiedSources(t, sid, ctxN(1)), []uint64{m1, m2})
	})
	w.requireOwnerKeyBesideCheckpoint(t, listenerwire.RouterSlot, 2)
	w.requireOwnerKeyBesideCheckpoint(t, 0, 2)
}

// takeoverRig is the router and partition 0 run by replica A, under which contexts 1 and 2 of a
// session registered, following alpha, and the router committed a checkpoint past both; replica
// B's connection runs through bProxy, whose answers a row sets before B starts.
type takeoverRig struct {
	*world
	sid       string
	armA      *router.Arm
	a         *running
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
	r.armA, r.a = w.startArm(t, 0, w.config("replica-a"))
	w.awaitAll(t, r.armA, "replica A to run the router and the partition")
	w.register(t, r.sid, ctxN(1), alpha)
	registered := w.register(t, r.sid, ctxN(2), alpha)
	w.awaitCheckpoint(t, 0, registered)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, registered)
	w.awaitMarker(t, r.sid, ctxN(2))
	r.committed = w.checkpointOf(t, listenerwire.RouterSlot)
	r.state = fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, r.contextSubject(t))
	return r
}

// contextSubject is the subject of context 2's state in envoy_fanout.
func (r *takeoverRig) contextSubject(t *testing.T) string {
	return fanouttest.StateSubject(r.contextKey(t))
}

// contextKey is the key of context 2's state in envoy_fanout.
func (r *takeoverRig) contextKey(t *testing.T) string {
	return store.RoutingPrefix + r.sid + "." + contextOf(t, r.sid, ctxN(2))
}

// skipContext injects a failed exact load into the router's private state chunk.
func (r *takeoverRig) skipContext(t *testing.T, n int) *testnats.ReplacedAnswers {
	t.Helper()
	return r.bProxy.NoMessageAnswers(t, "$JS.API.DIRECT.GET."+fanouttest.StateStream, r.contextSubject(t), n)
}

// startB starts replica B on the rig's connection, logging into the rig's logs.
func (r *takeoverRig) startB(t *testing.T) *router.Arm {
	t.Helper()
	cfg := r.config("replica-b")
	cfg.Logger = slog.New(&r.logs)
	arm, _ := r.startArmOn(t, r.bConn, r.bProxy, cfg)
	return arm
}

// requireRoutedToBoth fails the test unless B took the router over from A's checkpoint, and the
// partition, and copies an alpha source into context 2 and a direct message into both contexts:
// its router routes as both contexts follow.
func (r *takeoverRig) requireRoutedToBoth(t *testing.T, b *router.Arm) {
	t.Helper()
	r.awaitAll(t, b, "replica B to take the router and the partition over")
	if got := r.checkpointOf(t, listenerwire.RouterSlot); got < r.committed {
		t.Fatalf("B's router committed the checkpoint at %d, below A's last, %d", got, r.committed)
	}
	s := r.topic(t, alpha)
	mail := r.directMail(t, r.sid)
	r.awaitCheckpoint(t, 0, mail)
	r.awaitCheckpoint(t, listenerwire.RouterSlot, mail)
	r.requireCopies(t, "after B's checkpoints covered the sources", r.sid, ctxN(1), s, mail)
	r.requireCopies(t, "after B's checkpoints covered the sources", r.sid, ctxN(2), s, mail)
}

// (dl15) The router's takeover reads of its checkpoint and of the context states, and the arm's
// liveness read before it contends, each meet a stored key that answers not found once and reads
// whole after: one "not found" is never taken as absence. With the router's checkpoint read
// answered not found once, B reads the key's index and takes the router over from A's checkpoint;
// with its router's scan passing over context 2's state, B's router reads that key and routes alpha
// to the partition for both contexts; with the arm's round read of the router's liveness key and
// its acquisition's read of it again answered not found while A's router lives, B reads the key's
// index and the key once more, sees it live, writes nothing, and A keeps the router at its term.
func TestATakeoverReadOfAKeyThatAnswersNotFoundOnceReadsItAgain(t *testing.T) {
	t.Run("the checkpoint read", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		checkpoint := fanouttest.StateSubject(listenerwire.CheckpointKey(listenerwire.RouterSlot))
		missing := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), fanouttest.LastRead(checkpoint), 1)
		index := r.bProxy.RecordAnswers(fanouttest.StreamInfo(fanouttest.StateStream), fanouttest.IndexRead(checkpoint))
		r.requireRoutedToBoth(t, r.startB(t))
		fanouttest.RequireReplaced(t, "B's router-checkpoint read", missing)
		if len(index.Answers()) == 0 {
			t.Fatal("B read no index of its router's checkpoint key after the read that answered not found")
		}
	})
	t.Run("the state scan", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		skipped := r.skipContext(t, 1)
		r.requireRoutedToBoth(t, r.startB(t))
		fanouttest.RequireReplaced(t, "B's router's read of context 2's state", skipped)
	})
	t.Run("the liveness read", func(t *testing.T) {
		r := startTakeoverRig(t)
		reads := r.bProxy.NoMessageAnswers(t, fanouttest.DirectLastGet(fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(listenerwire.RouterSlot))), "", 2)
		b := r.startB(t)
		fanouttest.RequireReplaced(t, "B's reads of the router's liveness", reads)
		testwait.Until(t, "B's arm to read the router's liveness again, or to take the router", func() (int, bool) {
			return reads.Requests(), reads.Requests() >= 4 || b.Routing()
		})
		if b.Routing() {
			t.Fatal("B took the router from the live router of A")
		}
		r.requireOwnerKeyBesideCheckpoint(t, listenerwire.RouterSlot, 1)
		if !r.armA.Routing() {
			t.Fatal("A no longer runs the router")
		}
		if fanouttest.UnavailableKeyAlert(r.logs.Records(), fanouttest.LivenessStream, store.LivenessKey(listenerwire.RouterSlot)) {
			t.Fatal("B alerted on the router's liveness key its read again returned")
		}
	})
}

// (dl15) A context state the router's index lists, which its scan passed over and whose read by key
// answers not found again, stops the router's takeover with an alert, an Error log naming
// KV_envoy_fanout and the key (store.ErrKeyUnavailable), and B's router routes nothing on its
// absence; once the key reads whole, B takes the router over and routes as both contexts follow.
func TestAKeyTheIndexListsThatReadsAsNotFoundAgainStopsTheStepWithAnAlert(t *testing.T) {
	r := startTakeoverRig(t)
	r.a.crash(t)
	skipped := r.skipContext(t, testnats.UntilReleased)
	b := r.startB(t)
	testwait.Until(t, "B to alert that context 2's state is unavailable", func() (int, bool) {
		return len(r.logs.Records()), fanouttest.UnavailableKeyAlert(r.logs.Records(), fanouttest.StateStream, r.contextKey(t))
	})
	if b.Routing() {
		t.Fatal("B's router took its term while a context state it lists reads as not found")
	}
	skipped.Release()
	r.requireRoutedToBoth(t, b)
}

// openingReadsWait bounds the transport wait while the replica's clock is stopped. A sleep before
// the opening reads cannot finish; transport deadlines still use the test's wall-clock deadline.
const openingReadsWait = 10 * time.Second

// (dl21) A contender sends its opening reads as soon as the router's liveness key reads absent.
// The replica's clock stays stopped, so a wait before those reads cannot finish. Holding the
// subject-index request also checks that the owner-key and fence reads go out before its answer,
// the owner key's read in envoy_fanout's leader's index held too, and that no owner-key or
// checkpoint write precedes the absence check.
func TestAContenderSendsItsOpeningReadsAtOnceWithItsLivenessCheck(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 1)
	liveness := fanouttest.LivenessSubject(store.LivenessKey(listenerwire.RouterSlot))
	read := fanouttest.DirectLastGet(fanouttest.LivenessStream, liveness)
	first := proxy.Withhold(read, "")
	index := proxy.Withhold(fanouttest.StreamInfo(fanouttest.LivenessStream), fanouttest.IndexRead(liveness))
	ownerIndex := proxy.Withhold(fanouttest.StreamInfo(fanouttest.StateStream), fanouttest.IndexRead(fanouttest.StateSubject(store.OwnerKey(listenerwire.RouterSlot))))
	cfg := w.config("replica-b")
	cfg.Clock = clocktest.TimeoutsAtGiveUp(t, clocktest.New(time.Now()))
	b, _ := w.startArmOn(t, conn, proxy, cfg)
	testwait.Receive(t, "B's first read of the router's liveness key", first.Held())
	proxy.TakeSubjects(t)
	first.Release()
	if _, ok := testwait.Within(index.Held(), openingReadsWait); !ok {
		t.Fatalf("B sent no read of the router's liveness key's index within %v of its first read of the key: it waits before its opening reads", openingReadsWait)
	}
	if _, ok := testwait.Within(ownerIndex.Held(), openingReadsWait); !ok {
		t.Fatalf("B sent no read of the router's owner key in envoy_fanout's leader's index within %v while its read of the liveness key's index waits: the owner-key read goes out with the opening reads", openingReadsWait)
	}
	fanouttest.RequireTogether(t, proxy,
		[]string{read, fanouttest.MessageGet(bus.Stream)},
		fanouttest.StateSubject(store.OwnerKey(listenerwire.RouterSlot)), fanouttest.StateSubject(listenerwire.CheckpointKey(listenerwire.RouterSlot)))
	index.Release()
	ownerIndex.Release()
	w.awaitAll(t, b, "replica B to take the router and the partition")
}

func TestAContenderStartsEveryFreePartitionTogether(t *testing.T) {
	const partitions = 4
	w := startWorld(t, partitions, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 1)
	var indexes [partitions + 1]*testnats.Withheld
	for i := range indexes {
		slot := listenerwire.RouterSlot
		if i > 0 {
			slot = uint32(i - 1)
		}
		indexes[i] = proxy.Withhold(fanouttest.StreamInfo(fanouttest.LivenessStream),
			fanouttest.IndexRead(fanouttest.LivenessSubject(store.LivenessKey(slot))))
	}
	b, _ := w.startArmOn(t, conn, proxy, w.config("replica-b"))
	for i, index := range indexes {
		if _, ok := testwait.Within(index.Held(), openingReadsWait); !ok {
			t.Fatalf("slot %d's acquisition sent no opening index read while the others wait: free slots must start together", i)
		}
	}
	if owned := b.Owned(); len(owned) != 0 || b.Routing() {
		t.Fatalf("B owns %v and routing %t before its held absence checks answer", owned, b.Routing())
	}
	for _, index := range indexes {
		index.Release()
	}
	w.awaitAll(t, b, "B to acquire the router and all four free partitions")
}

// A slot whose liveness key a contender's round finds held, and its next round finds gone, is taken
// at that next round while the takeover the first round started still runs: a round waits for no
// takeover, so each comes one read interval after the last. A live owner's router key, which the
// operator writes, holds the router back at B's first round, which takes the partition; the test
// holds that takeover at its opening index read and deletes the router's key, and B starts the
// router's takeover while the partition's still waits.
func TestASlotFoundFreeAtTheNextReadIsTakenWhileAnEarlierTakeoverRuns(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	released := fanouttest.HoldLiveness(t, w.ops, listenerwire.RouterSlot, "replica-a")
	conn, proxy := w.rig.ConnectFanout(t, 1)
	index := func(slot uint32) *testnats.Withheld {
		return proxy.Withhold(fanouttest.StreamInfo(fanouttest.LivenessStream), fanouttest.IndexRead(fanouttest.LivenessSubject(store.LivenessKey(slot))))
	}
	partition, routerIndex := index(0), index(listenerwire.RouterSlot)
	b, _ := w.startArmOn(t, conn, proxy, w.config("replica-b"))
	testwait.Receive(t, "the partition's takeover to send its opening index read", partition.Held())
	released()
	if _, ok := testwait.Within(routerIndex.Held(), openingReadsWait); !ok {
		t.Fatalf("B started no takeover of the router within %v of its key's delete while the partition's takeover waited: a round must wait for no earlier round's takeover", openingReadsWait)
	}
	partition.Release()
	routerIndex.Release()
	w.awaitAll(t, b, "B to take the router and the partition")
}

// (dl20) A router that drains deletes the router's liveness key, and the bucket keeps the delete
// marker for the key's age, so the stream's index lists the key while every read of it through the
// bucket answers not found. A contender that finds the key gone reads it again through the bucket
// and, once that read answers not found too, through the guard's reads: the index lists the key,
// and the key's last message, read at the leader, is the delete marker, so the key is absent, and
// it contends with no alert. Replica A runs the router and the partition and drains; replica B
// reads the marker, takes the router and the partition over, and alerts on nothing.
func TestADrainedOwnersDeletedLivenessKeyIsAbsentWithNoAlert(t *testing.T) {
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{})
			armA, a := w.startArm(t, 0, w.config("replica-a"))
			w.awaitAll(t, armA, "replica A to run the router and the partition")
			a.drained(t)
			key := store.LivenessKey(listenerwire.RouterSlot)
			subject := fanouttest.LivenessSubject(key)
			if operation == "PURGE" {
				bucket, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(testnats.Context(t), "envoy_fanout_liveness")
				if err != nil {
					t.Fatalf("open the liveness bucket: %v", err)
				}
				if err := bucket.Purge(testnats.Context(t), key); err != nil {
					t.Fatalf("purge the drained router's liveness key: %v", err)
				}
			}
			marker := fanouttest.LastOn(t, w.ops.Leader(fanouttest.LivenessStream), fanouttest.LivenessStream, subject)
			if got := natsgo.Header(marker.Header).Get("KV-Operation"); got != operation {
				t.Fatalf("the drained router's key holds operation %q, want %s", got, operation)
			}
			conn, proxy := w.rig.ConnectFanout(t, 1)
			again := proxy.RecordAnswers(fanouttest.MessageGet(fanouttest.LivenessStream), fanouttest.LastRead(subject))
			var logs logtest.Recorder
			cfg := w.config("replica-b")
			cfg.Logger = slog.New(&logs)
			armB, _ := w.startArmOn(t, conn, proxy, cfg)
			testwait.Until(t, "B to take the router or alert on its liveness marker", func() (bool, bool) {
				routing := armB.Routing()
				return routing, routing || fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.LivenessStream, key)
			})
			if len(again.Answers()) == 0 {
				t.Fatal("B took the router over with no leader read of its liveness marker: the marker aged out first")
			}
			if fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.LivenessStream, key) {
				t.Fatal("B alerted on the drained router's liveness marker")
			}
			w.awaitAll(t, armB, "replica B to take the router and the partition over")
		})
	}
}

type routerGapRig struct {
	*world
	sid   string
	end   gapEnd
	f, m1 uint64
	// m2 is the direct message damageB stores past f, and m3 the one stored while the router is
	// held in the phase damaged, neither of which any router routes while f is damaged.
	m2, m3 uint64
	// bRun is the run of damageB's arm, bLogs what it logged, and stopped the router's owner key it
	// left at its stop in the phase damaged.
	bRun    *running
	bLogs   *logtest.Recorder
	stopped listenerwire.FanoutOwner
	bConn   *natsgo.Conn
	bProxy  *testnats.Proxy
	// unlisted answers the reads of the deleted list by router B, and then by the holder
	// startHolder runs, with listed, the list as it stood before f's delete, until released
	// (deleteFUnlisted).
	listed   testnats.Answer
	unlisted *testnats.ReplacedAnswers
	// dConn is the connection of the holder startHolder runs, and dProxy its proxy. owners is the
	// run of the partition owners the rig starts, the session's partition alone on a rig made for
	// fDeleted. Both connections reconnect, so a row can hold their writes as a restore's writer
	// hold does (reconnect).
	dConn  *natsgo.Conn
	dProxy *testnats.Proxy
	owners *running
}

// gapEnd is how a row takes f out of ENVOY_NOTIFICATIONS, which its gap rig is made for.
type gapEnd int

const (
	// fStays: nothing takes f out.
	fStays gapEnd = iota
	// fDeleted: the operator deletes f (deleteF) from a stream made without deny_delete
	// (fanouttest.Options.NotificationsAllowDeletes), as a server's repair of a damaged block
	// leaves the messages it lost on the stream's deleted list, and denies deletes again before
	// router B reads the stream.
	fDeleted
	// fAgesOut: age takes the stream's front past f (fanouttest.AgeOut), with m1 stored once the
	// stream has stored nothing for fanouttest.AgeGap, so age can take f and keep m1.
	fAgesOut
)

// startRouterGapRig starts the gap rig made for end on stores of options, whose
// NotificationsAllowDeletes end sets.
func startRouterGapRig(t *testing.T, end gapEnd, options fanouttest.Options) *routerGapRig {
	t.Helper()
	// While the stream allows deletes no validation record's claim can be checked
	// (store.ErrClaimUnavailable), so no owner of partition 0 activates until deleteF denies them
	// again: the fDeleted row puts the session on partition 1 of two, whose owner runs alone until
	// then.
	partitions, partition := uint32(1), uint32(0)
	if end == fDeleted {
		partitions, partition = 2, 1
	}
	options.NotificationsAllowDeletes = end == fDeleted
	w := startWorld(t, partitions, options)
	r := &routerGapRig{world: w, sid: w.sessionIn(t, "ses_gap", partition), end: end}
	r.bConn, r.bProxy = w.rig.ConnectFanout(t, 2)
	owners := w.config("owners")
	if end == fAgesOut {
		// A pass record each PassEvery would leave the stream no quiet AgeGap after f.
		owners.Authority.PassEvery = time.Hour
	}
	conn, proxy := w.rig.ConnectFanout(t, 0, reconnecting()...)
	if end == fDeleted {
		_, r.owners = w.startOwnersOn(t, conn, proxy, owners, partition)
	} else {
		_, r.owners = w.startOwnersOn(t, conn, proxy, owners)
	}
	cfg := w.config("router-a")
	cfg.CheckpointEvery = time.Hour
	_, routerA := w.startRouter(t, 1, cfg)
	w.register(t, r.sid, ctxN(1), alpha)
	w.awaitMarker(t, r.sid, ctxN(1))
	r.f = w.topic(t, gamma)
	if end == fAgesOut {
		fanouttest.AwaitAgeGap(t, w.ops)
	}
	r.m1 = w.directMail(t, r.sid)
	w.awaitCopies(t, "router A's route of m1", r.sid, ctxN(1), r.m1)
	routerA.crash(t)
	return r
}

// deleteF deletes f as the operator: an interior delete, before m1, which the stream's deleted
// list names. The operator then denies deletes and purges again, so router B reads the gap under
// production's settings, and partition 0 gets its owner, which none could have while the stream
// allowed deletes, so that router B's arm contends for the router alone. The rig is made for
// fDeleted.
func (r *routerGapRig) deleteF(t *testing.T) {
	t.Helper()
	if err := r.notifications(t).DeleteMsg(testnats.Context(t), r.f); err != nil {
		t.Fatalf("delete f at %d: %v", r.f, err)
	}
	fanouttest.DenyNotificationsDeletes(t, r.ops)
	cfg := r.config("replica-c")
	cfg.Authority.PassEvery = time.Hour
	r.startOwners(t, 0, cfg, 0)
}

// deleteFUnlisted deletes f (deleteF) once the stream holds the delivery that exposes the gap, and
// has router B's reads of the deleted list answer the list as it stood just before, until the
// test releases r.unlisted: f's delete stands for a repair that B's reads meet only then.
func (r *routerGapRig) deleteFUnlisted(t *testing.T) {
	t.Helper()
	recorded := r.bProxy.RecordAnswers(streamInfo, deletedDetails)
	request(t, r.bConn, streamInfo, `{"deleted_details":true}`)
	r.deleteF(t)
	r.listed = recorded.Answers()[0]
	r.unlisted = r.bProxy.StaleAnswers(streamInfo, deletedDetails, testnats.UntilReleased, r.listed)
}

// streamInfo is the subject of a STREAM.INFO of ENVOY_NOTIFICATIONS, and deletedDetails the part of
// the gap read's request that asks it for the stream's deleted list.
const deletedDetails = `"deleted_details"`

var streamInfo = "$JS.API.STREAM.INFO." + bus.Stream

func TestASkippedRangeReadThatAnswersNoMessageTakesNoLaterSource(t *testing.T) {
	r := startRouterGapRig(t, fStays, fanouttest.Options{})
	m2 := r.directMail(t, r.sid)
	at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	var logs logtest.Recorder
	cfg := r.config("router-b")
	cfg.Logger = slog.New(&logs)
	b, err := router.ActivateRouter(testnats.Context(t), r.bConn, cfg)
	if err != nil {
		t.Fatalf("router B's takeover: %v", err)
	}
	t.Cleanup(b.Close)
	start(t, "router B", r.bConn, b.Drain, b.Run)

	fanouttest.AwaitRereads(t, "router B's reads of the gap at f", at, cfg.RetryEvery, func() bool {
		return len(r.copiedSources(t, r.sid, ctxN(1))) > 1
	})
	if copied := r.copiedSources(t, r.sid, ctxN(1)); !slices.Equal(copied, []uint64{r.m1}) {
		t.Fatalf("while router B's reads of the gap answer no message, the mailbox holds copies of %v, want m1's alone (%d): B routed a source past the gap", copied, r.m1)
	}
	if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); ok {
		t.Fatalf("router B alerted on %s at %d before a read store.DamageRecheck after its first miss", stream, seq)
	}
	at.Release()
	r.awaitCopies(t, "once router B's reads answer", r.sid, ctxN(1), r.m1, m2)
}

func TestARouterStopsWhereTwoReadsThirtySecondsApartMissASkippedSequenceAndRoutesNothingPastIt(t *testing.T) {
	r := startRouterGapRig(t, fStays, fanouttest.Options{})
	r.damageB(t)
	r.requireHeldInPlace(t)
}

// damageB runs replica B as an arm, which takes the router once router A's liveness ages out, on
// a clock whose time the test moves (advance) and whose waits run on the wall clock, with every
// read of f answered no message (at) and no deleted list naming f: router B reads f again with no
// alert until the test moves the clock past store.DamageRecheck, and at its next read alerts,
// naming the stream and f, and stops routing (store.ErrDamaged, store.DamagedError), with no copy
// past m1, the router's owner key left in the phase damaged with the record of f
// (fanouttest.RequireDamagedOwnerKey). On a rig made for fDeleted, f is deleted before B starts,
// and B's reads of the deleted list do not name it until the test releases r.unlisted
// (deleteFUnlisted).
func (r *routerGapRig) damageB(t *testing.T) (arm *router.Arm, advance func(time.Duration), at *testnats.ReplacedAnswers) {
	t.Helper()
	r.m2 = r.directMail(t, r.sid)
	if r.end == fDeleted {
		r.deleteFUnlisted(t)
	}
	at = r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	ahead := fanouttest.Ahead()
	r.bLogs = &logtest.Recorder{}
	cfg := r.config("replica-b")
	cfg.Logger = slog.New(r.bLogs)
	cfg.Clock = ahead
	arm, r.bRun = r.startArmOn(t, r.bConn, r.bProxy, cfg)

	fanouttest.RequireReplaced(t, "router B's first read of f", at)
	stopped := func() error { return fanouttest.LoggedError(r.bLogs.Records(), store.ErrDamaged) }
	if !fanouttest.AwaitRereads(t, "router B's reads of f", at, cfg.RetryEvery, func() bool { return stopped() != nil }) {
		t.Fatalf("router B stopped with %v before a read store.DamageRecheck after its first miss of f", stopped())
	}
	if stream, seq, ok := fanouttest.DamageAlert(r.bLogs.Records()); ok {
		t.Fatalf("router B alerted on %s at %d before a read store.DamageRecheck after its first miss", stream, seq)
	}
	r.requireCopies(t, "while router B's reads of f miss it", r.sid, ctxN(1), r.m1)
	ahead.Advance(store.DamageRecheck)
	testwait.Until(t, "router B to stop at f", func() (error, bool) {
		err := stopped()
		return err, err != nil
	})
	if stream, seq, ok := fanouttest.DamageAlert(r.bLogs.Records()); !ok || stream != bus.Stream || seq != r.f {
		t.Fatalf("router B's alert names %s at %d (alerted: %t), want %s at %d", stream, seq, ok, bus.Stream, r.f)
	}
	var damaged *store.DamagedError
	if stop := stopped(); !errors.As(stop, &damaged) || damaged.Stream != bus.Stream || damaged.Seq != r.f {
		t.Fatalf("router B stopped with %v, want its stop at the damaged record of %s at %d", stop, bus.Stream, r.f)
	}
	r.requireCopies(t, "after router B's stop", r.sid, ctxN(1), r.m1)
	r.stopped = fanouttest.RequireDamagedOwnerKey(t, r.ops, listenerwire.RouterSlot, listenerwire.FanoutDamageKindSkippedSequence, listenerwire.FanoutDamageStreamNotifications, r.f)
	return arm, ahead.Advance, at
}

// requireHeld requires holder to take the router within fanouttest.ReplicaLossBound of since, at
// a term above the one stopped holds, to route nothing past m1, so its owners copy nothing and
// store no marker, while the direct message m3 arrives, and to keep the router's owner key in the
// phase damaged with the record of f.
func (r *routerGapRig) requireHeld(t *testing.T, holder string, since time.Time) {
	t.Helper()
	fanouttest.AwaitTakeover(t, r.ops, listenerwire.RouterSlot, holder, r.stopped.Term, since)
	fanouttest.RequireStoresNothing(t, r.ops, listenerwire.RouterSlot, func() { r.m3 = r.directMail(t, r.sid) })
	r.requireCopies(t, "while "+holder+" holds the router in the phase damaged", r.sid, ctxN(1), r.m1)
	fanouttest.RequireDamagedOwnerKey(t, r.ops, listenerwire.RouterSlot, listenerwire.FanoutDamageKindSkippedSequence, listenerwire.FanoutDamageStreamNotifications, r.f)
}

// requireHeldInPlace requires B, whose router stopped at damage while its replica lives, to hold
// the router at that router's term with no takeover, routing nothing past m1, so its owners copy
// nothing and store no marker, while the direct message m3 arrives, its owner key damaged with the
// record of f.
func (r *routerGapRig) requireHeldInPlace(t *testing.T) {
	t.Helper()
	fanouttest.RequireStoresNothing(t, r.ops, listenerwire.RouterSlot, func() { r.m3 = r.directMail(t, r.sid) })
	r.requireCopies(t, "while B holds the router in the phase damaged", r.sid, ctxN(1), r.m1)
	key := fanouttest.RequireDamagedOwnerKey(t, r.ops, listenerwire.RouterSlot, listenerwire.FanoutDamageKindSkippedSequence, listenerwire.FanoutDamageStreamNotifications, r.f)
	if key.Holder != r.stopped.Holder || key.Term != r.stopped.Term {
		t.Fatalf("the router's owner key names %s at term %d while B lives, want B's own %s at term %d: a contender took the router", key.Holder, key.Term, r.stopped.Holder, r.stopped.Term)
	}
}

// requireResumedInPlace requires router B to have left the phase damaged at its own term, with no
// takeover: the router's owner key active, still B's at the term it stopped at.
func (r *routerGapRig) requireResumedInPlace(t *testing.T) {
	t.Helper()
	if key := fanouttest.OwnerKey(t, r.ops, listenerwire.RouterSlot); key.Phase != listenerwire.FanoutPhaseActive || key.Holder != r.stopped.Holder || key.Term != r.stopped.Term {
		t.Fatalf("the router's owner key holds %+v once the damage ended, want B's own active at term %d: B did not resume in place", key, r.stopped.Term)
	}
}

// copiesWithin is how long requireResumed waits for the copies once the router has left the phase
// damaged: its recovery from its checkpoint and the owners' copies take many retry intervals, and a
// resumption that never comes fails the row in minutes.
const copiesWithin = 2 * time.Minute

// requireResumed requires the router to route again once its holder has left the phase damaged: a
// direct message m4 stored now is copied within copiesWithin, and where copies, the mailbox then
// holds a copy of each of m1, m2, m3 and m4, once and in that order.
func (r *routerGapRig) requireResumed(t *testing.T, what string, copies bool) {
	t.Helper()
	m4 := r.directMail(t, r.sid)
	want := []uint64{r.m1, r.m2, r.m3, m4}
	done := func(got []uint64) bool { return slices.Equal(got, want) }
	if !copies {
		want = []uint64{m4}
		done = func(got []uint64) bool { return slices.Contains(got, m4) }
	}
	for until := time.Now().Add(copiesWithin); ; testwait.Pause(100 * time.Millisecond) {
		got := r.copiedSources(t, r.sid, ctxN(1))
		if done(got) {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("%s: the mailbox holds copies of %v %v after the router's holder left the phase damaged, want %v among them", what, got, copiesWithin, want)
		}
	}
}

// startHolder runs holder's arm on a connection of its own through member, one that reconnects
// (dConn), with every read of f there answered no message (at), a logger into logs, and a clock
// whose time the test moves (advance) and whose waits run on the wall clock. On a rig made for
// fDeleted, the holder's reads of the deleted list do not name f either, until the test releases
// r.unlisted.
func (r *routerGapRig) startHolder(t *testing.T, holder string, member int) (advance func(time.Duration), at *testnats.ReplacedAnswers, logs *logtest.Recorder) {
	t.Helper()
	conn, proxy := r.rig.ConnectFanout(t, member, reconnecting()...)
	r.dConn, r.dProxy = conn, proxy
	at = proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	if r.end == fDeleted {
		r.unlisted = proxy.StaleAnswers(streamInfo, deletedDetails, testnats.UntilReleased, r.listed)
	}
	ahead := fanouttest.Ahead()
	logs = &logtest.Recorder{}
	cfg := r.config(holder)
	cfg.Logger = slog.New(logs)
	cfg.Clock = ahead
	r.startArmOn(t, conn, proxy, cfg)
	return ahead.Advance, at, logs
}

// (dl13) A stopped router whose replica lives holds the router slot at its term, renewing its
// liveness, and resumes it itself once the damage ends: router B stops at the damaged f
// (damageB), and holds the slot with no takeover, its owner key damaged with the record of f,
// routing nothing while m3 arrives (requireHeldInPlace). B reads f again, alerting, only once
// store.DamageRelease has passed on its clock; then each row ends the damage, and once
// store.DamageRelease more has passed B clears the phase damaged (fanouttest.RequireDamageRelease),
// where the row says so at its own term, and routes again: m4 and, where the row says so, each of
// m1 to m4 is copied once and in order. Where the stream's first sequence passes f, B's read of f
// again finds it gone by age and the router stops (store.ErrLeftByAge), and B takes the router
// again at a new term.
func TestADamagedRouterIsTakenAgainOnceItsRecordReadsWholeIsDeletedOrLeaves(t *testing.T) {
	for _, row := range []struct {
		name            string
		gap             gapEnd
		end             func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers)
		copies, inPlace bool
	}{
		{"the record reads whole", fStays, func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) { at.Release() }, true, true},
		{"the deleted list names the record", fDeleted, func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) { r.unlisted.Release() }, true, true},
		{"the stream's first sequence passes the record", fAgesOut, func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) {
			fanouttest.AgeOut(t, r.ops, r.m1)
		}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRouterGapRig(t, row.gap, fanouttest.Options{LivenessAge: shortLivenessAge})
			_, advance, at := r.damageB(t)
			r.requireHeldInPlace(t)
			fanouttest.RequireDamageRelease(t, r.ops, listenerwire.RouterSlot, advance, at, r.bLogs.Records, func() { row.end(t, r, at) })
			if row.inPlace {
				r.requireResumedInPlace(t)
			}
			r.requireResumed(t, "once router B left the phase damaged", row.copies)
		})
	}
}

// (dl13) The router slot's stop at damage is held in its owner key, not in the memory of the
// replica whose router stopped: router B stops at the damaged f with the alert, the router's owner
// key damaged with the record of the skipped sequence f under ENVOY_NOTIFICATIONS' identity
// (damageB), and B is killed, with no release. Replica D, an arm whose every read of f answers no
// message, takes the router within fanouttest.ReplicaLossBound of the kill, its owner key still
// damaged with that record, and routes nothing while m3 arrives (requireHeld); it reads f again,
// alerting, only once store.DamageRelease has passed on its clock, and once each row ends the
// damage and store.DamageRelease more has passed, it clears the phase damaged
// (fanouttest.RequireDamageRelease) and routes again: m4 and, where the row says so, each of m1 to
// m4 is copied once and in order. Where a restore gives the stream a new identity, its writer hold
// cuts D's connection and the partition owners', so the owners, which run on, read the new
// identity too; D's reads of f answer no message until D has left the phase damaged on the new
// identity alone, and answer f whole after, as the restored stream holds it. In the row where B
// lives, D contends beside it and takes nothing, since B's router renews its liveness: B holds the
// slot at its own term (requireHeldInPlace) and, once f reads whole, resumes it itself within
// store.DamageRelease and fanouttest.ReplicaLossBound. In the last row D is killed after its first
// write of the owner key and before it installs its copy fence: replica E, whose reads of f answer
// it whole, takes the router, reads the phase damaged with the record there and keeps it, and
// routes nothing while m3 arrives.
func TestADamagedRouterSlotStaysStoppedAcrossAKillAndResumesOnceItsRecordReadsWhole(t *testing.T) {
	for _, row := range []struct {
		name   string
		gap    gapEnd
		end    func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers)
		copies bool
		// restored, where set, gives the stream what its restore brought back, once the holder has
		// left the phase damaged.
		restored func(at *testnats.ReplacedAnswers)
	}{
		{"the record reads whole", fStays, func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) { at.Release() }, true, nil},
		{"the deleted list names the record", fDeleted, func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) { r.unlisted.Release() }, true, nil},
		{"the stream's first sequence passes the record", fAgesOut, func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) {
			fanouttest.AgeOut(t, r.ops, r.m1)
		}, false, nil},
		{"a restore gives the stream a new identity", fStays, func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) {
			fanouttest.ReidentifyNotifications(t, r.ops, "notifications-restored", "restore-notifications-1")
			reconnect(t, r.ops, r.dConn, r.dProxy, listenerwire.RouterSlot, "replica-d", fanouttest.OwnerTerm(t, r.ops, listenerwire.RouterSlot))
			reconnect(t, r.ops, r.owners.conn, r.owners.proxy, 0, "owners", fanouttest.OwnerTerm(t, r.ops, 0))
		}, false, func(at *testnats.ReplacedAnswers) { at.Release() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRouterGapRig(t, row.gap, fanouttest.Options{})
			r.damageB(t)
			killed := time.Now()
			r.bRun.crash(t)
			advance, at, logs := r.startHolder(t, "replica-d", 1)
			r.requireHeld(t, "replica-d", killed)
			fanouttest.RequireDamageRelease(t, r.ops, listenerwire.RouterSlot, advance, at, logs.Records, func() { row.end(t, r, at) })
			if row.restored != nil {
				row.restored(at)
			}
			r.requireResumed(t, "once D left the phase damaged", row.copies)
		})
	}
	t.Run("the record reads whole while the stopped router lives", func(t *testing.T) {
		r := startRouterGapRig(t, fStays, fanouttest.Options{})
		_, advance, at := r.damageB(t)
		r.startHolder(t, "replica-d", 1)
		testwait.Pause(fanouttest.ReplicaLossBound)
		r.requireHeldInPlace(t)
		fanouttest.RequireDamageRelease(t, r.ops, listenerwire.RouterSlot, advance, at, r.bLogs.Records, at.Release)
		r.requireResumedInPlace(t)
		r.requireResumed(t, "once router B left the phase damaged", true)
	})
	t.Run("a contender killed between its owner-key write and its fence", func(t *testing.T) {
		r := startRouterGapRig(t, fStays, fanouttest.Options{})
		r.damageB(t)
		r.bRun.crash(t)
		wrote := make(chan struct{})
		var once sync.Once
		cfg := r.config("replica-d")
		cfg.AfterOwnerKey = func(ctx context.Context, p uint32) error {
			if p != listenerwire.RouterSlot {
				return nil
			}
			once.Do(func() { close(wrote) })
			<-ctx.Done()
			return ctx.Err()
		}
		conn, proxy := r.rig.ConnectFanout(t, 1)
		_, d := r.startArmOn(t, conn, proxy, cfg)
		testwait.Receive(t, "D's first write of the router's owner key", wrote)
		written := fanouttest.OwnerKey(t, r.ops, listenerwire.RouterSlot)
		if written.Holder != "replica-d" || written.Term <= r.stopped.Term {
			t.Fatalf("the router's owner key holds %+v after D's first write, want D's at a term above %d", written, r.stopped.Term)
		}
		killed := time.Now()
		d.crash(t)
		conn, proxy = r.rig.ConnectFanout(t, 0)
		r.startArmOn(t, conn, proxy, r.config("replica-e"))
		r.stopped = written
		r.requireHeld(t, "replica-e", killed)
	})
}

func (r *routerGapRig) notifications(t *testing.T) jetstream.Stream {
	t.Helper()
	stream, err := r.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	return stream
}

// A router whose checkpoint lies below ENVOY_NOTIFICATIONS' first sequence routes on from the
// sequence before that first, and the live owner whose last source lies below it takes the gap
// behind a retention marker, as an owner's activation does where retention passed its checkpoint.
// Contexts 1 and 2 of a session follow alpha; router A routes s1, commits it and crashes. s2, s3
// and s4 are stored on alpha while no router runs, s4 AgeGap after s3, and age takes the stream's
// front to s4: the stream holds no source after router A's checkpoint, nor after the last source
// the partition's live owner has, before s4. Router B takes the router over, and neither it nor
// the owner stops: each mailbox holds its registration marker, the copy of s1, one retention
// marker whose gap starts after s1 and no later than s2, and the copies of s4 and of s5, stored
// after B took over, in that order, and the router's checkpoint passes s5.
func TestARouterCheckpointBelowTheStreamsFirstRoutesOnBehindARetentionMarker(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_retention", 0)
	contexts := []string{ctxN(1), ctxN(2)}
	cfg := w.config("owners")
	// Age takes the owner's copy fence with the stream's front, and a pass record is the one write
	// of this test the fence guards.
	cfg.Authority.PassEvery = time.Hour
	_, owners := w.startOwners(t, 0, cfg)
	_, routerA := w.startRouter(t, 1, w.config("router-a"))
	for _, n := range contexts {
		w.register(t, sid, n, alpha)
		w.awaitMarker(t, sid, n)
	}
	s1 := w.topic(t, alpha)
	for _, n := range contexts {
		w.awaitCopies(t, "router A's route of s1", sid, n, s1)
	}
	w.awaitCheckpoint(t, listenerwire.RouterSlot, s1)
	routerA.crash(t)

	s2 := w.topic(t, alpha)
	w.topic(t, alpha)
	fanouttest.AwaitAgeGap(t, w.ops)
	s4 := w.topic(t, alpha)
	fanouttest.AgeOut(t, w.ops, s4)

	_, routerB := w.startRouter(t, 2, w.config("router-b"))
	s5 := w.topic(t, alpha)
	running := func() {
		routerB.requireRunning(t)
		owners.requireRunning(t)
	}
	want := []string{native.MarkerRegistration, "copy " + native.FormatSequence(s1), retentionInGap, "copy " + native.FormatSequence(s4), "copy " + native.FormatSequence(s5)}
	for _, n := range contexts {
		testwait.Until(t, fmt.Sprintf("router B's routes past the aged-out front into %s's context %s", sid, n), func() ([]string, bool) {
			running()
			got := w.mailboxLog(t, sid, n, s1+1, s2)
			return got, slices.Equal(got, want)
		})
	}
	testwait.Until(t, fmt.Sprintf("router B's checkpoint to pass s5, at %d", s5), func() (uint64, bool) {
		running()
		got := w.checkpointOf(t, listenerwire.RouterSlot)
		return got, got >= s5
	})
}

// A routed source that leaves ENVOY_NOTIFICATIONS by age before its owner reads it is taken behind
// a retention marker, not passed over: the owner stores the marker of the gap that starts at it in
// each registered mailbox of its partition before any write of a later source, and a gone source
// routed after it lies in the same gap. Contexts 1 and 2 of a session follow alpha; router A routes
// their registrations, commits them and crashes. s1 and s2 are stored on alpha, and router B takes
// the router over while the owner's read of s1 is held back; s3 is stored AgeGap after s2, and age
// takes the stream's front to s3, so the owner's read of s1, once let through, answers s3. Neither
// the owner nor router B stops, and each mailbox holds its registration marker, one retention
// marker whose gap starts at s1 and the copy of s3, in that order.
func TestARoutedSourceThatLeavesByAgeBeforeItsOwnerReadsItIsTakenBehindARetentionMarker(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_aged", 0)
	contexts := []string{ctxN(1), ctxN(2)}
	cfg := w.config("owners")
	// Age takes the owner's copy fence with the stream's front, and a pass record is the one write
	// of this test the fence guards.
	cfg.Authority.PassEvery = time.Hour
	_, owners := w.startOwners(t, 0, cfg)
	_, routerA := w.startRouter(t, 1, w.config("router-a"))
	var registered uint64
	for _, n := range contexts {
		registered = w.register(t, sid, n, alpha)
		w.awaitMarker(t, sid, n)
	}
	w.awaitCheckpoint(t, listenerwire.RouterSlot, registered)
	routerA.crash(t)

	s1 := w.topic(t, alpha)
	s2 := w.topic(t, alpha)
	read := owners.proxy.Withhold(fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(s1, ">"))
	_, routerB := w.startRouter(t, 2, w.config("router-b"))
	testwait.Receive(t, "the owner's read of the routed s1", read.Held())
	fanouttest.AwaitAgeGap(t, w.ops)
	s3 := w.topic(t, alpha)
	fanouttest.AgeOut(t, w.ops, s3)
	read.Release()

	want := []string{native.MarkerRegistration, retentionInGap, "copy " + native.FormatSequence(s3)}
	for _, n := range contexts {
		testwait.Until(t, fmt.Sprintf("router B's route of s3 into %s's context %s", sid, n), func() ([]uint64, bool) {
			routerB.requireRunning(t)
			owners.requireRunning(t)
			got := w.copiedSources(t, sid, n)
			return got, slices.Contains(got, s3)
		})
		if got := w.mailboxLog(t, sid, n, s1, s1); !slices.Equal(got, want) {
			t.Fatalf("once router B routed s3, %s's mailbox in its context %s holds %v, want %v: the owner passed over s1 (%d) or s2 (%d), which age took before it read them, with no single retention marker from s1 before the copy of s3",
				sid, n, got, want, s1, s2)
		}
	}
	owners.requireRunning(t)
}

// retentionInGap and retentionOutsideGap are mailboxLog's lines of a retention marker whose gap
// starts within the sequences it names, and of one whose gap starts outside them.
const (
	retentionInGap      = "retention gap from within the gone range"
	retentionOutsideGap = "retention gap from outside the gone range"
)

// mailboxLog is what sid's mailbox in ctx holds but its term markers, in the mailbox's order: "copy
// <seq>" for a copy of the source at seq, retentionInGap for a retention marker whose id names a gap
// of ENVOY_NOTIFICATIONS' identity that starts at a sequence from first through last
// (native.FanoutMarkerID), retentionOutsideGap for any other retention marker, and the kind of any
// other marker.
func (w *world) mailboxLog(t *testing.T, sid, ctx string, first, last uint64) []string {
	t.Helper()
	mailbox := mailboxOf(t, sid, ctx)
	var out []string
	for _, msg := range fanouttest.ApplicationMailboxItems(t, w.messagesOn(t, native.MailboxStream, mailbox)) {
		header := natsgo.Header(msg.Header)
		switch marker := header.Get(native.HeaderMarker); {
		case marker == "":
			out = append(out, "copy "+header.Get(native.HeaderSourceSeq))
		case marker == native.MarkerGap && header.Get(native.HeaderGapKind) == native.GapKindRetention:
			line := retentionOutsideGap
			for seq := first; seq <= last; seq++ {
				id, err := native.FanoutMarkerID(native.FanoutMarker{Kind: native.GapKindRetention, GapStreamID: w.notifications, GapFirstSeq: seq, MailboxSubject: mailbox})
				if err != nil {
					t.Fatalf("the id of a retention marker in %s from %d: %v", mailbox, seq, err)
				}
				if got := header.Get(jetstream.MsgIDHeader); got == native.FanoutMsgIDPrefix+id || strings.HasPrefix(got, native.FanoutMsgIDPrefix+id+":") {
					line = retentionInGap
				}
			}
			out = append(out, line)
		default:
			out = append(out, marker)
		}
	}
	return out
}
