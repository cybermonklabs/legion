//go:build natslive

package scan_test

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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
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
	arm, err := scan.New(conn, w.pinnedThrough(t, proxy, cfg))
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
			aCfg := w.config("replica-a")
			aCfg.Authority.PassEvery = time.Hour
			a := w.startArm(t, 0, aCfg)
			w.awaitOwned(t, a.Arm, "replica A to own the partition")
			w.awaitCheckpoint(t, 0, contexts[ctxN(1)].Register(alpha))
			w.awaitMarker(t, sid, ctxN(1))

			checkpointRead := fanouttest.LastRead(fanouttest.StateSubject(listenerwire.CheckpointKey(0)))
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
				Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "widgets", Projects: []string{project}}},
			})
			if err != nil {
				t.Fatalf("encode the authority change: %v", err)
			}
			changed := w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: change})
			index, err := listenerwire.EncodeCatchup(listenerwire.CatchupAuthorityIndex{
				Keys: []listenerwire.CatchupAuthorityIndexKey{{Key: "acme.widgets", Seq: changed}},
			})
			if err != nil {
				t.Fatalf("encode the authority index: %v", err)
			}
			pass, err := listenerwire.EncodeCatchup(fanouttest.NamedPass(t, w.ops, listenerwire.CatchupPassRecord{
				AuthorityIndexSeq: w.publish(t, w.writer, &natsgo.Msg{Subject: native.AuthorityIndexSubject, Data: index}),
				Projects:          []listenerwire.CatchupPassProject{{Project: project, Outcome: listenerwire.CatchupPassSucceeded}},
			}))
			if err != nil {
				t.Fatalf("encode the authority pass: %v", err)
			}
			w.awaitCheckpoint(t, 0, w.publish(t, w.writer, &natsgo.Msg{Subject: native.AuthorityPassSubject, Data: pass}))
			committed := w.checkpoint(t, 0)
			state := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream,
				fanouttest.StateSubject(store.ContextPrefix(0)+sid+"."+contextOf(t, sid, ctxN(2))))
			a.crash(t)
			githubSubject := "notifications.github.acme.widgets.pr"
			github := w.publish(t, w.writer, &natsgo.Msg{Subject: githubSubject, Data: fanouttest.GitHubEvent(t, githubSubject, fanouttest.RepositoryPayload("acme/widgets"))})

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
			awaitBy(t, time.Now().Add(fanouttest.ReplicaLossBound), "B's decision of the GitHub source and the later direct message", func() bool {
				return slices.Contains(w.copiedSources(t, sid, ctxN(2)), m2)
			})
			w.requireCopies(t, "after B decided the source under its recovered authority", sid, ctxN(2), github, s, m1, m2)
			w.awaitCopies(t, "after B's takeover", sid, ctxN(1), m1, m2)
			w.requireCopies(t, "after B's takeover, in the retired context", sid, ctxN(3))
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
	sid string
	end gapEnd
	// partition is the session's, which B's owner takes over.
	partition uint32
	m1, f0, f uint64
	// m2 is the direct message damageB stores past f, and m3 the one stored while the partition is
	// held in the phase damaged, neither of which any owner copies while f is damaged.
	m2, m3 uint64
	bConn  *natsgo.Conn
	bProxy *testnats.Proxy
	// unlisted answers the reads of the deleted list by B, and then by the holder startHolder runs,
	// with listed, the list as it stood before f's delete, until released (deleteFUnlisted).
	listed   testnats.Answer
	unlisted *testnats.ReplacedAnswers
	// bLogs is what damageB's arm logged, and stopped the owner key it left at its stop in the
	// phase damaged.
	bLogs   *logtest.Recorder
	stopped listenerwire.FanoutOwner
}

// gapEnd is how a row takes f out of ENVOY_NOTIFICATIONS, which its gap rig is made for.
type gapEnd int

const (
	// fStays: nothing takes f out.
	fStays gapEnd = iota
	// fDeleted: the operator deletes f (deleteF) from a stream made without deny_delete
	// (fanouttest.Options.NotificationsAllowDeletes), as a server's repair of a damaged block
	// leaves the messages it lost on the stream's deleted list, and denies deletes again before B
	// reads the stream.
	fDeleted
	// fAgesOut: age takes the stream's front past f (ageOutF), with m1 stored once the stream has
	// stored nothing for fanouttest.AgeGap, so age can take f and keep m1.
	fAgesOut
)

func startGapRig(t *testing.T, end gapEnd) *gapRig {
	t.Helper()
	// While the stream allows deletes no validation record's claim can be checked
	// (store.ErrClaimUnavailable), so no owner of partition 0 activates until deleteF denies them
	// again: the fDeleted rows put the session on partition 1 of two.
	partitions, partition := uint32(1), uint32(0)
	if end == fDeleted {
		partitions, partition = 2, 1
	}
	w := startWorld(t, partitions, fanouttest.Options{NotificationsAllowDeletes: end == fDeleted})
	r := &gapRig{world: w, sid: w.sessionIn(t, "ses_gap", partition), end: end, partition: partition}
	r.bConn, r.bProxy = w.rig.ConnectFanout(t, 1)
	cfg := w.config("replica-a")
	cfg.CheckpointEvery = time.Hour
	cfg.Authority.PassEvery = time.Hour
	a := w.startArm(t, 0, cfg)
	if end == fDeleted {
		testwait.Until(t, "replica A to own the session's partition", func() ([]uint32, bool) {
			owned := a.Owned()
			return owned, slices.Equal(owned, []uint32{partition})
		})
	} else {
		w.awaitOwned(t, a.Arm, "replica A to own the partition")
	}
	w.register(t, r.sid, ctxN(1), alpha)
	w.awaitMarker(t, r.sid, ctxN(1))
	r.f0, r.f = w.topic(t, gamma), w.topic(t, gamma)
	if r.f != r.f0+1 {
		t.Fatalf("the sources f0 and f are at %d and %d, want them one after the other", r.f0, r.f)
	}
	if end == fAgesOut {
		fanouttest.AwaitAgeGap(t, w.ops)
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
	cfg := r.config("replica-b")
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(logs)
	cfg.Clock = clk
	p, err := activatePartition(testnats.Context(t), r.bConn, r.pinnedThrough(t, r.bProxy, cfg), r.partition)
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
// deleted list names. The operator then denies deletes and purges again, so B reads the gap under
// production's settings, and replica C runs partition 0, which no owner could while the stream
// allowed deletes, renewing its liveness so that an arm of B contends for the session's partition
// alone. The rig is made for fDeleted.
func (r *gapRig) deleteF(t *testing.T) {
	t.Helper()
	stream, err := r.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	if err := stream.DeleteMsg(testnats.Context(t), r.f); err != nil {
		t.Fatalf("delete f at %d: %v", r.f, err)
	}
	fanouttest.DenyNotificationsDeletes(t, r.ops)
	cfg := r.config("replica-c")
	cfg.Authority.PassEvery = time.Hour
	r.startPartition(t, 2, cfg, 0)
}

// deleteFUnlisted deletes f (deleteF) once the stream holds the delivery that exposes the gap, and
// has B's reads of the deleted list answer the list as it stood just before, until the test
// releases r.unlisted: f's delete stands for a repair that B's reads meet only then.
func (r *gapRig) deleteFUnlisted(t *testing.T) {
	t.Helper()
	recorded := r.bProxy.RecordAnswers(streamInfo, deletedDetails)
	request(t, r.bConn, streamInfo, `{"deleted_details":true}`)
	r.deleteF(t)
	r.listed = recorded.Answers()[0]
	r.unlisted = r.bProxy.StaleAnswers(streamInfo, deletedDetails, testnats.UntilReleased, r.listed)
}

// ageOutF lets age take the stream's front past f: the stream's first sequence is m1's, and
// nothing below it is on the deleted list. The rig is made for fAgesOut.
func (r *gapRig) ageOutF(t *testing.T) {
	t.Helper()
	fanouttest.AgeOut(t, r.ops, r.m1)
}

// requireNoAlert fails the test where logs hold a damage alert (fanouttest.DamageAlert).
func requireNoAlert(t *testing.T, logs *logtest.Recorder, what string) {
	t.Helper()
	if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); ok {
		t.Fatalf("%s: B alerted on %s at %d", what, stream, seq)
	}
}

// awaitBCopies waits until the session's mailbox in its first context holds a copy of each source
// of want, once each and in that order, and nothing else. It fails the test at once where B's run
// ends first, or where logs, B's log, holds a damage alert first: an owner that alerts holds its
// slot, so its run does not end, and it copies again only once a read store.DamageRelease later
// finds the damage ended.
func (r *gapRig) awaitBCopies(t *testing.T, what string, b *bRun, logs *logtest.Recorder, want ...uint64) {
	t.Helper()
	copied := testwait.Until(t, fmt.Sprintf("%s: the copies %v in the mailbox", what, want), func() ([]uint64, bool) {
		if _, _, alerted := fanouttest.DamageAlert(logs.Records()); alerted || b.ended() {
			return nil, true
		}
		got := r.copiedSources(t, r.sid, ctxN(1))
		return got, slices.Equal(got, want)
	})
	if copied == nil {
		requireNoAlert(t, logs, fmt.Sprintf("%s, before the mailbox held the copies %v", what, want))
		t.Fatalf("%s: B's owner ended its run with %v before the mailbox held the copies %v", what, b.err, want)
	}
}

// A gap cannot be settled from a prefix that ends below the delivery which exposed it. Keeping
// all later deliveries behind the gap must not prevent recovery once the reads answer again.
func TestASkippedRangeReadThatAnswersNoMessageTakesNoLaterSource(t *testing.T) {
	r := startGapRig(t, fStays)
	recorded := r.bProxy.RecordAnswers(streamInfo, deletedDetails)
	request(t, r.bConn, streamInfo, `{"deleted_details":true}`)
	m2 := r.directMail(t, r.sid)
	at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	info := r.bProxy.StaleAnswers(streamInfo, deletedDetails, testnats.UntilReleased, recorded.Answers()[0])
	var logs logtest.Recorder
	b := r.startB(t, &logs, nil)

	fanouttest.RequireReplaced(t, "B's first read of the gap at f", at)
	reread := fanouttest.AwaitRereads(t, "B's reads of the gap at f", at, r.config("replica-b").RetryEvery, func() bool {
		return b.ended() || len(r.copiedSources(t, r.sid, ctxN(1))) > 1
	})
	m3 := r.directMail(t, r.sid)
	reads := at.Requests()
	testwait.Until(t, "B to read the gap again while m3 waits", func() (int, bool) {
		n := at.Requests()
		return n, n > reads || b.ended() || len(r.copiedSources(t, r.sid, ctxN(1))) > 1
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
	r.awaitBCopies(t, "once B's reads answer without another delivery", b, &logs, r.m1, m2, m3)
	m4 := r.directMail(t, r.sid)
	r.awaitBCopies(t, "after the recovered gap", b, &logs, r.m1, m2, m3, m4)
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
		r := startGapRig(t, fAgesOut)
		r.directMail(t, r.sid)
		at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f0), testnats.UntilReleased)
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		fanouttest.RequireReplaced(t, "B's first read of f0", at)
		r.ageOutF(t)
		testwait.Receive(t, "B's owner to stop at f0, below the stream's first sequence", b.done)
		if !errors.Is(b.err, store.ErrLeftByAge) {
			t.Fatalf("B's owner ended its run with %v, want its stop for a sequence that left by age (store.ErrLeftByAge)", b.err)
		}
		requireNoAlert(t, &logs, "at a sequence that left by age")
		r.requireCopies(t, "at B's stop", r.sid, ctxN(1), r.m1)
	})
	t.Run("a listed deletion", func(t *testing.T) {
		r := startGapRig(t, fDeleted)
		r.deleteF(t)
		m2 := r.directMail(t, r.sid)
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		r.awaitBCopies(t, "B's copy of m2 past the deleted f", b, &logs, r.m1, m2)
		requireNoAlert(t, &logs, "at a sequence the deleted list names")
	})
	t.Run("a sequence one read dropped", func(t *testing.T) {
		// B's first read of f answers no message, and its next returns f: B takes f and m2 on that
		// read again, with nothing more stored, rather than at a later delivery.
		r := startGapRig(t, fStays)
		m2 := r.directMail(t, r.sid)
		at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), 1)
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		fanouttest.RequireReplaced(t, "B's first read of f", at)
		r.awaitBCopies(t, "B's copy of m2 once its read of f again returns f", b, &logs, r.m1, m2)
		if reads := at.Requests(); reads < 2 {
			t.Fatalf("B read f %d times before it copied m2, want a read again after the one that answered no message", reads)
		}
		requireNoAlert(t, &logs, "at a sequence one read missed")
	})
	t.Run("a stale deleted list", func(t *testing.T) {
		// f is deleted, and B's first read of the deleted list is answered from before the delete:
		// B passes f at its next read, whose list names it.
		r := startGapRig(t, fDeleted)
		m2 := r.directMail(t, r.sid)
		recorded := r.bProxy.RecordAnswers(streamInfo, deletedDetails)
		request(t, r.bConn, streamInfo, `{"deleted_details":true}`)
		r.deleteF(t)
		info := r.bProxy.StaleAnswers(streamInfo, deletedDetails, 1, recorded.Answers()[0])
		var logs logtest.Recorder
		b := r.startB(t, &logs, nil)
		fanouttest.RequireReplaced(t, "B's first read of the deleted list", info)
		r.awaitBCopies(t, "B's copy of m2 once a deleted list names f", b, &logs, r.m1, m2)
		if reads := info.Requests(); reads < 2 {
			t.Fatalf("B read the deleted list %d times before it copied m2, want a read again after the stale one", reads)
		}
		requireNoAlert(t, &logs, "at a sequence the second deleted list names")
	})
	t.Run("real damage", func(t *testing.T) {
		// Every read of f answers no message, and no deleted list names it (damageB): B's owner,
		// whose replica lives, holds the partition at its term and copies nothing past m1.
		r := startGapRig(t, fStays)
		r.damageB(t)
		r.requireHeldInPlace(t)
	})
}

func TestARecordNoReadReturnsStopsTheOwnerWithAnAlert(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		name, end := "a record the stream cannot load", fStays
		if deleted {
			name, end = "an interior delete the deleted list names", fDeleted
		}
		t.Run(name, func(t *testing.T) {
			r := startGapRig(t, end)
			if !deleted {
				r.damageB(t)
				r.requireHeldInPlace(t)
				return
			}
			r.deleteF(t)
			m2 := r.directMail(t, r.sid)
			var logs logtest.Recorder
			cfg := r.config("replica-b")
			cfg.Authority.PassEvery = time.Hour
			cfg.Logger = slog.New(&logs)
			r.startArmOn(t, r.bConn, r.bProxy, cfg)
			r.awaitCopies(t, "B's copy of m2 past the deleted f", r.sid, ctxN(1), r.m1, m2)
			requireNoAlert(t, &logs, "at a sequence the deleted list names")
		})
	}
}

// damageB runs replica B as an arm, which takes the partition once A's liveness ages out, on a
// clock whose time the test moves (advance) and whose waits run on the wall clock, with every read
// of f answered no message (at) and no deleted list naming f: B's owner reads f again with no alert
// until the test moves the clock past store.DamageRecheck, and at its next read alerts, naming the
// stream and f, and stops copying (store.ErrDamaged, store.DamagedError), with no copy past m1, its
// owner key left in the phase damaged with the record of f (fanouttest.RequireDamagedOwnerKey). On
// a rig made for fDeleted, f is deleted before B starts, and B's reads of the deleted list do not
// name it until the test releases r.unlisted (deleteFUnlisted).
func (r *gapRig) damageB(t *testing.T) (b *replica, advance func(time.Duration), at *testnats.ReplacedAnswers) {
	t.Helper()
	r.m2 = r.directMail(t, r.sid)
	if r.end == fDeleted {
		r.deleteFUnlisted(t)
	}
	at = r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	ahead := fanouttest.Ahead()
	r.bLogs = &logtest.Recorder{}
	cfg := r.config("replica-b")
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(r.bLogs)
	cfg.Clock = ahead
	b = r.startArmOn(t, r.bConn, r.bProxy, cfg)
	fanouttest.RequireReplaced(t, "B's first read of f", at)
	stopped := func() error { return fanouttest.LoggedError(r.bLogs.Records(), store.ErrDamaged) }
	if !fanouttest.AwaitRereads(t, "B's reads of f", at, cfg.RetryEvery, func() bool { return stopped() != nil }) {
		t.Fatalf("B's owner stopped with %v before a read store.DamageRecheck after its first miss of f", stopped())
	}
	requireNoAlert(t, r.bLogs, "before a read store.DamageRecheck after its first miss")
	r.requireCopies(t, "while B's reads of f miss it", r.sid, ctxN(1), r.m1)
	ahead.Advance(store.DamageRecheck)
	testwait.Until(t, "B's owner to stop at f", func() (error, bool) {
		err := stopped()
		return err, err != nil
	})
	if stream, seq, ok := fanouttest.DamageAlert(r.bLogs.Records()); !ok || stream != bus.Stream || seq != r.f {
		t.Fatalf("B's alert names %s at %d (alerted: %t), want %s at %d", stream, seq, ok, bus.Stream, r.f)
	}
	var damaged *store.DamagedError
	if stop := stopped(); !errors.As(stop, &damaged) || damaged.Stream != bus.Stream || damaged.Seq != r.f {
		t.Fatalf("B's owner stopped with %v, want its stop at the damaged record of %s at %d", stop, bus.Stream, r.f)
	}
	r.requireCopies(t, "after B's stop", r.sid, ctxN(1), r.m1)
	r.stopped = fanouttest.RequireDamagedOwnerKey(t, r.ops, r.partition, listenerwire.FanoutDamageKindSkippedSequence, listenerwire.FanoutDamageStreamNotifications, r.f)
	return b, ahead.Advance, at
}

// requireHeld requires holder to take the partition within fanouttest.ReplicaLossBound of since,
// at a term above the one stopped holds, to copy nothing past m1 and store no marker while the
// direct message m3 arrives, and to keep its owner key in the phase damaged with the record of f.
func (r *gapRig) requireHeld(t *testing.T, holder string, since time.Time) {
	t.Helper()
	fanouttest.AwaitTakeover(t, r.ops, r.partition, holder, r.stopped.Term, since)
	fanouttest.RequireStoresNothing(t, r.ops, r.partition, func() { r.m3 = r.directMail(t, r.sid) })
	r.requireCopies(t, "while "+holder+" holds the partition in the phase damaged", r.sid, ctxN(1), r.m1)
	fanouttest.RequireDamagedOwnerKey(t, r.ops, r.partition, listenerwire.FanoutDamageKindSkippedSequence, listenerwire.FanoutDamageStreamNotifications, r.f)
}

// requireHeldInPlace requires B, whose owner stopped at damage while its replica lives, to hold
// the partition at that owner's term with no takeover, copying nothing past m1 and storing no
// marker while the direct message m3 arrives, its owner key damaged with the record of f.
func (r *gapRig) requireHeldInPlace(t *testing.T) {
	t.Helper()
	fanouttest.RequireStoresNothing(t, r.ops, r.partition, func() { r.m3 = r.directMail(t, r.sid) })
	r.requireCopies(t, "while B holds the partition in the phase damaged", r.sid, ctxN(1), r.m1)
	key := fanouttest.RequireDamagedOwnerKey(t, r.ops, r.partition, listenerwire.FanoutDamageKindSkippedSequence, listenerwire.FanoutDamageStreamNotifications, r.f)
	if key.Holder != r.stopped.Holder || key.Term != r.stopped.Term {
		t.Fatalf("the owner key names %s at term %d while B lives, want B's own %s at term %d: a contender took the partition", key.Holder, key.Term, r.stopped.Holder, r.stopped.Term)
	}
}

// requireResumedInPlace requires B's owner to have left the phase damaged at its own term, with
// no takeover: the owner key active, still B's at the term it stopped at.
func (r *gapRig) requireResumedInPlace(t *testing.T) {
	t.Helper()
	if key := fanouttest.OwnerKey(t, r.ops, r.partition); key.Phase != listenerwire.FanoutPhaseActive || key.Holder != r.stopped.Holder || key.Term != r.stopped.Term {
		t.Fatalf("the owner key holds %+v once the damage ended, want B's own active at term %d: B did not resume in place", key, r.stopped.Term)
	}
}

// copiesWithin is how long requireResumed waits for the copies a partition makes once it has left
// the phase damaged: its recovery from its checkpoint and its rebuild take many retry intervals, and
// a resumption that never comes fails the row in minutes.
const copiesWithin = 2 * time.Minute

// requireResumed requires the partition to copy again once its holder has left the phase damaged:
// a direct message m4 stored now is copied within copiesWithin, and where copies, the mailbox then
// holds a copy of each of m1, m2, m3 and m4, once and in that order.
func (r *gapRig) requireResumed(t *testing.T, what string, copies bool) {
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
			t.Fatalf("%s: the mailbox holds copies of %v %v after its holder left the phase damaged, want %v among them", what, got, copiesWithin, want)
		}
	}
}

// startHolder runs holder's arm on a connection of its own through member, with every read of f
// there answered no message (at), a logger into logs, and a clock whose time the test moves
// (advance) and whose waits run on the wall clock. On a rig made for fDeleted, the holder's reads
// of the deleted list do not name f either, until the test releases r.unlisted.
func (r *gapRig) startHolder(t *testing.T, holder string, member int) (advance func(time.Duration), at *testnats.ReplacedAnswers, logs *logtest.Recorder) {
	t.Helper()
	conn, proxy := r.rig.ConnectFanout(t, member)
	at = proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	if r.end == fDeleted {
		r.unlisted = proxy.StaleAnswers(streamInfo, deletedDetails, testnats.UntilReleased, r.listed)
	}
	ahead := fanouttest.Ahead()
	logs = &logtest.Recorder{}
	cfg := r.config(holder)
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(logs)
	cfg.Clock = ahead
	r.startArmOn(t, conn, proxy, cfg)
	return ahead.Advance, at, logs
}

// (dl13) A stopped owner whose replica lives holds its partition at its term, renewing its
// liveness, and resumes it itself once the damage ends: B's owner stops at the damaged f
// (damageB), and holds the partition with no takeover, its owner key damaged with the record of f,
// copying nothing while m3 arrives (requireHeldInPlace). B reads f again, alerting, only once
// store.DamageRelease has passed on its clock; then each row ends the damage, and once
// store.DamageRelease more has passed B clears the phase damaged (fanouttest.RequireDamageRelease),
// where the row says so at its own term, and copies again: m4 and, where the row says so, each of
// m1 to m4 once and in order. Where the stream's first sequence passes f, B's read of f again
// finds it gone by age and its owner stops (store.ErrLeftByAge), and B takes the partition again
// at a new term behind a retention marker.
func TestADamagedPartitionIsTakenAgainOnceItsRecordReadsWholeIsDeletedOrLeaves(t *testing.T) {
	for _, row := range []struct {
		name            string
		gap             gapEnd
		end             func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers)
		copies, inPlace bool
	}{
		{"the record reads whole", fStays, func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { at.Release() }, true, true},
		{"the deleted list names the record", fDeleted, func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { r.unlisted.Release() }, true, true},
		{"the stream's first sequence passes the record", fAgesOut, func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { r.ageOutF(t) }, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startGapRig(t, row.gap)
			_, advance, at := r.damageB(t)
			r.requireHeldInPlace(t)
			fanouttest.RequireDamageRelease(t, r.ops, r.partition, advance, at, r.bLogs.Records, func() { row.end(t, r, at) })
			if row.inPlace {
				r.requireResumedInPlace(t)
			}
			r.requireResumed(t, "once B left the phase damaged", row.copies)
		})
	}
}

// (dl13) A partition's stop at damage is held in its owner key, not in the memory of the replica
// whose owner stopped: B's owner stops at the damaged f with the alert, its owner key damaged with
// the record of the skipped sequence f under ENVOY_NOTIFICATIONS' identity (damageB), and B is
// killed, with no release. Replica D, whose every read of f answers no message, takes the
// partition within fanouttest.ReplicaLossBound of the kill, its owner key still damaged with that
// record, and copies nothing while m3 arrives (requireHeld); it reads f again, alerting, only once
// store.DamageRelease has passed on its clock, and once each row ends the damage and
// store.DamageRelease more has passed, it clears the phase damaged (fanouttest.RequireDamageRelease)
// and copies again: m4 and, where the row says so, each of m1 to m4 once and in order. Where a
// restore gives the stream a new identity, D's reads of f answer no message until D has left the
// phase damaged on the new identity alone, and answer f whole after, as the restored stream holds
// it. In the row where B lives, D contends beside it and takes nothing, since B's owner renews its
// liveness: B holds the partition at its own term (requireHeldInPlace) and, once f reads whole,
// resumes it itself within store.DamageRelease and fanouttest.ReplicaLossBound. In the last row D
// is killed after its first write of the owner key and before it installs a fence: replica E,
// whose reads of f answer it whole, takes the partition, reads the phase damaged with the record
// there and keeps it, and copies nothing while m3 arrives.
func TestADamagedPartitionStaysStoppedAcrossAKillAndResumesOnceItsRecordReadsWhole(t *testing.T) {
	for _, row := range []struct {
		name   string
		gap    gapEnd
		end    func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers)
		copies bool
		// restored, where set, gives the stream what its restore brought back, once the holder has
		// left the phase damaged.
		restored func(at *testnats.ReplacedAnswers)
	}{
		{"the record reads whole", fStays, func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { at.Release() }, true, nil},
		{"the deleted list names the record", fDeleted, func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { r.unlisted.Release() }, true, nil},
		{"the stream's first sequence passes the record", fAgesOut, func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) { r.ageOutF(t) }, false, nil},
		{"a restore gives the stream a new identity", fStays, func(t *testing.T, r *gapRig, at *testnats.ReplacedAnswers) {
			fanouttest.ReidentifyNotifications(t, r.ops, "notifications-restored", "restore-notifications-1")
		}, false, func(at *testnats.ReplacedAnswers) { at.Release() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startGapRig(t, row.gap)
			b, _, _ := r.damageB(t)
			killed := time.Now()
			b.crash(t)
			advance, at, logs := r.startHolder(t, "replica-d", 0)
			r.requireHeld(t, "replica-d", killed)
			fanouttest.RequireDamageRelease(t, r.ops, r.partition, advance, at, logs.Records, func() { row.end(t, r, at) })
			if row.restored != nil {
				row.restored(at)
			}
			r.requireResumed(t, "once D left the phase damaged", row.copies)
		})
	}
	t.Run("the record reads whole while the stopped owner lives", func(t *testing.T) {
		r := startGapRig(t, fStays)
		_, advance, at := r.damageB(t)
		r.startHolder(t, "replica-d", 0)
		testwait.Pause(fanouttest.ReplicaLossBound)
		r.requireHeldInPlace(t)
		fanouttest.RequireDamageRelease(t, r.ops, r.partition, advance, at, r.bLogs.Records, at.Release)
		r.requireResumedInPlace(t)
		r.requireResumed(t, "once B left the phase damaged", true)
	})
	t.Run("a contender killed between its owner-key write and its fences", func(t *testing.T) {
		r := startGapRig(t, fStays)
		b, _, _ := r.damageB(t)
		b.crash(t)
		wrote := make(chan struct{})
		var once sync.Once
		cfg := r.config("replica-d")
		cfg.Authority.PassEvery = time.Hour
		cfg.AfterOwnerKey = func(ctx context.Context, p uint32) error {
			if p != r.partition {
				return nil
			}
			once.Do(func() { close(wrote) })
			<-ctx.Done()
			return ctx.Err()
		}
		conn, proxy := r.rig.ConnectFanout(t, 0)
		d := r.startArmOn(t, conn, proxy, cfg)
		testwait.Receive(t, "D's first write of the owner key", wrote)
		written := fanouttest.OwnerKey(t, r.ops, r.partition)
		if written.Holder != "replica-d" || written.Term <= r.stopped.Term {
			t.Fatalf("the owner key holds %+v after D's first write, want D's at a term above %d", written, r.stopped.Term)
		}
		killed := time.Now()
		d.crash(t)
		conn, proxy = r.rig.ConnectFanout(t, 2)
		cfg = r.config("replica-e")
		cfg.Authority.PassEvery = time.Hour
		r.startArmOn(t, conn, proxy, cfg)
		r.stopped = written
		r.requireHeld(t, "replica-e", killed)
	})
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
		{"before the owner key's creation", fanouttest.StateSubject(listenerwire.CheckpointKey(0)), 1},
		{"during the owner key's creation", fanouttest.StateSubject(store.OwnerKey(0)), 1},
		{"after the owner key's creation", native.CopyFenceSubject(0), 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_first", 0)
			w.register(t, sid, ctxN(1), alpha)
			aConn, aProxy := w.rig.ConnectFanout(t, 0)
			held := aProxy.Withhold(row.subject, "")
			a := w.startArmOn(t, aConn, aProxy, w.config("replica-a"))
			testwait.Receive(t, "A's write to be held back", held.Held())
			a.crash(t)
			by := time.Now().Add(fanouttest.RetryBound)

			b := w.startArm(t, 1, w.config("replica-b"))
			awaitBy(t, by, "replica B to take the partition over", func() bool { return slices.Equal(b.Owned(), []uint32{0}) })
			w.awaitMarker(t, sid, ctxN(1))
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
	if _, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](fanouttest.LastOn(t, leader, fanouttest.StateStream, fanouttest.StateSubject(listenerwire.CheckpointKey(partition))).Data); err != nil {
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
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAStateBucketRestoredFromBeforeTheFirstAcquisitionIsAcquiredAboveEveryFence(t *testing.T) {
	w := startWorld(t, 1, snapshotWorld)
	sid := w.sessionIn(t, "ses_restore", 0)
	w.register(t, sid, ctxN(1), alpha)
	snap, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(fanouttest.StateStream), fanouttest.StateStream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", fanouttest.StateStream, err)
	}
	a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitOwned(t, a.Arm, "replica A to own the partition")
	m1 := w.directMail(t, sid)
	w.awaitCopies(t, "A's copy", sid, ctxN(1), m1)
	a.drain(t)

	restoreStream(t, w.ops, fanouttest.StateStream, snap)
	by := time.Now().Add(fanouttest.RetryBound)
	b := w.startArm(t, 1, w.config("replica-b"))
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
	r.a = w.startArm(t, 0, w.config("replica-a"))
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
	return store.ContextPrefix(0) + r.sid + "." + contextOf(t, r.sid, ctxN(2))
}

// skipContext injects a failed exact load into an atomic state chunk.
func (r *takeoverRig) skipContext(t *testing.T, n int) *testnats.ReplacedAnswers {
	t.Helper()
	return r.bProxy.NoMessageAnswers(t, "$JS.API.DIRECT.GET."+fanouttest.StateStream, r.contextSubject(t), n)
}

// startB starts replica B on the rig's connection, logging into the rig's logs.
func (r *takeoverRig) startB(t *testing.T) *replica {
	t.Helper()
	cfg := r.config("replica-b")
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
		checkpoint := fanouttest.StateSubject(listenerwire.CheckpointKey(0))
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
			fanouttest.LastRead(fanouttest.StateSubject(listenerwire.CheckpointKey(0))), testnats.UntilReleased)
		b := r.startB(t)
		r.awaitAlert(t, b, fanouttest.StateStream, listenerwire.CheckpointKey(0))
		missing.Release()
		r.requireCopiedToBoth(t, b)
	})
	t.Run("the state scan", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		skipped := r.skipContext(t, testnats.UntilReleased)
		b := r.startB(t)
		r.awaitAlert(t, b, fanouttest.StateStream, r.contextKey(t))
		skipped.Release()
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

// A takeover's state read that a replica short of the witness answers decides nothing and is read
// again with a warning, not an alert: any replica of envoy_fanout answers a direct get, and one
// that has not stored up to the witness ends a multi_last with "404 No Results" (nats-server
// v2.15.4 stream.go, getDirectMulti), which B's chunk reads are answered here. Answered so once, B
// logs no Error and takes the partition over. Answered so until released, B alerts once, with an
// Error naming envoy_fanout's stream, only when its clock has passed store.StateReadAlertAfter
// since the first, owns nothing meanwhile, and takes the partition over once the answers end. An
// answer that is not short, a message the read did not ask for, alerts at once: B logs one Error
// that reads the chunk's keys as unavailable (store.ErrKeyUnavailable), and takes the partition
// over once the answer is whole.
func TestATakeoverStateReadShortOfItsWitnessIsReadAgainAndAlertsOnlyPastItsBound(t *testing.T) {
	shortAnswer := testnats.Answer{Header: []byte("NATS/1.0 404 No Results\r\n\r\n")}
	chunkRead := `"multi_last":["` + fanouttest.StateSubject(listenerwire.CheckpointKey(0)) + `"`
	direct := "$JS.API.DIRECT.GET." + fanouttest.StateStream
	stateReadAlerts := func(records []slog.Record) []slog.Record {
		var alerts []slog.Record
		for _, record := range records {
			if record.Level == slog.LevelError && strings.HasPrefix(record.Message, "a takeover's read of the partition's state has decided nothing") {
				alerts = append(alerts, record)
			}
		}
		return alerts
	}
	t.Run("answered short once", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		short := r.bProxy.StaleAnswers(direct, chunkRead, 1, shortAnswer)
		b := r.startB(t)
		testwait.Receive(t, "B's state read answered short of its witness", short.Replaced())
		r.requireCopiedToBoth(t, b)
		for _, record := range r.logs.Records() {
			if record.Level == slog.LevelError {
				t.Fatalf("B logged an Error, %q, over a state read a replica answered short of the witness once", record.Message)
			}
		}
	})
	t.Run("answered with a message it did not ask for", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		unasked := fmt.Sprintf("NATS/1.0\r\nNats-Stream: %s\r\nNats-Subject: %s\r\nNats-Sequence: 1\r\nNats-Time-Stamp: %s\r\n\r\n",
			fanouttest.StateStream, fanouttest.StateSubject(store.ContextPrefix(0)+"unasked"), time.Now().UTC().Format(time.RFC3339Nano))
		invalid := r.bProxy.StaleAnswers(direct, chunkRead, 1, testnats.Answer{Header: []byte(unasked), Data: []byte("{}")})
		b := r.startB(t)
		testwait.Receive(t, "B's state read answered with a message it did not ask for", invalid.Replaced())
		r.requireCopiedToBoth(t, b)
		var alerts int
		for _, record := range r.logs.Records() {
			if record.Level != slog.LevelError {
				continue
			}
			record.Attrs(func(attr slog.Attr) bool {
				if err, ok := attr.Value.Any().(error); ok && attr.Key == "error" && errors.Is(err, store.ErrKeyUnavailable) {
					alerts++
				}
				return true
			})
		}
		if alerts != 1 {
			t.Fatalf("B logged %d Errors that read a key unavailable over one chunk answer it did not ask for, want 1", alerts)
		}
	})
	t.Run("answered short past the bound", func(t *testing.T) {
		r := startTakeoverRig(t)
		r.a.crash(t)
		short := r.bProxy.StaleAnswers(direct, chunkRead, testnats.UntilReleased, shortAnswer)
		ahead := fanouttest.Ahead()
		cfg := r.config("replica-b")
		cfg.Logger = slog.New(&r.logs)
		cfg.Clock = ahead
		b := r.startArmOn(t, r.bConn, r.bProxy, cfg)
		testwait.Until(t, "B to read its state again after a short answer", func() (int, bool) {
			return short.Requests(), short.Requests() >= 2
		})
		if n := len(stateReadAlerts(r.logs.Records())); n != 0 {
			t.Fatalf("B alerted %d times that its state read decides nothing, before store.StateReadAlertAfter had passed", n)
		}
		ahead.Advance(store.StateReadAlertAfter)
		testwait.Until(t, "B to alert that its state read decides nothing", func() (int, bool) {
			n := len(stateReadAlerts(r.logs.Records()))
			return n, n > 0
		})
		reads := short.Requests()
		testwait.Until(t, "B to read its state again after its alert", func() (int, bool) {
			return short.Requests(), short.Requests() >= reads+2
		})
		alerts := stateReadAlerts(r.logs.Records())
		if len(alerts) != 1 {
			t.Fatalf("B alerted %d times that its state read decides nothing, want once", len(alerts))
		}
		var stream string
		alerts[0].Attrs(func(attr slog.Attr) bool {
			if attr.Key == "stream" {
				stream = attr.Value.String()
			}
			return true
		})
		if stream != fanouttest.StateStream {
			t.Fatalf("B's alert names stream %q, want %s", stream, fanouttest.StateStream)
		}
		if owned := b.Owned(); len(owned) != 0 {
			t.Fatalf("B owns %v while its state read decides nothing", owned)
		}
		short.Release()
		r.requireCopiedToBoth(t, b)
	})
}

// openingReadsWait bounds the transport wait while the replica's clock is stopped. A sleep before
// the opening reads cannot finish; transport deadlines still use the test's wall-clock deadline.
const openingReadsWait = 10 * time.Second

// (dl21) A contender sends its opening reads as soon as its liveness read finds the key gone.
// The replica's clock stays stopped, so a wait before those reads cannot finish. Holding the
// subject-index request also checks that the owner-key and fence reads go out before its answer,
// the owner key's read in envoy_fanout's leader's index held too, and that no owner-key or
// checkpoint write precedes the absence check.
func TestAContenderSendsItsOpeningReadsAtOnceWithItsLivenessCheck(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 1)
	liveness := fanouttest.LivenessSubject(store.LivenessKey(0))
	read := fanouttest.DirectLastGet(fanouttest.LivenessStream, liveness)
	first := proxy.Withhold(read, "")
	index := proxy.Withhold(fanouttest.StreamInfo(fanouttest.LivenessStream), fanouttest.IndexRead(liveness))
	ownerIndex := proxy.Withhold(fanouttest.StreamInfo(fanouttest.StateStream), fanouttest.IndexRead(fanouttest.StateSubject(store.OwnerKey(0))))
	cfg := w.config("replica-b")
	cfg.Clock = clocktest.TimeoutsAtGiveUp(t, clocktest.New(time.Now()))
	b := w.startArmOn(t, conn, proxy, cfg)
	testwait.Receive(t, "B's first read of the liveness key", first.Held())
	proxy.TakeSubjects(t)
	first.Release()
	if _, ok := testwait.Within(index.Held(), openingReadsWait); !ok {
		t.Fatalf("B sent no read of the liveness key's index within %v of its first read of the key: it waits before its opening reads", openingReadsWait)
	}
	if _, ok := testwait.Within(ownerIndex.Held(), openingReadsWait); !ok {
		t.Fatalf("B sent no read of the owner key in envoy_fanout's leader's index within %v while its read of the liveness key's index waits: the owner-key read goes out with the opening reads", openingReadsWait)
	}
	fanouttest.RequireTogether(t, proxy,
		[]string{read, fanouttest.MessageGet(bus.Stream)},
		fanouttest.StateSubject(store.OwnerKey(0)), fanouttest.StateSubject(listenerwire.CheckpointKey(0)))
	index.Release()
	ownerIndex.Release()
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
	b := w.startArmOn(t, conn, proxy, w.config("replica-b"))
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

// A partition whose liveness key a contender's round finds held, and its next round finds gone, is
// taken at that next round while the takeover the first round started still runs: a round waits
// for no takeover, so each comes one read interval after the last. A live owner's key of partition
// 1, which the operator writes, holds that partition back at B's first round, which takes partition
// 0; the test holds that takeover at its opening index read and deletes partition 1's key, and B
// starts partition 1's takeover while partition 0's still waits.
func TestASlotFoundFreeAtTheNextReadIsTakenWhileAnEarlierTakeoverRuns(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	released := fanouttest.HoldLiveness(t, w.ops, 1, "replica-a")
	conn, proxy := w.rig.ConnectFanout(t, 1)
	index := func(p uint32) *testnats.Withheld {
		return proxy.Withhold(fanouttest.StreamInfo(fanouttest.LivenessStream), fanouttest.IndexRead(fanouttest.LivenessSubject(store.LivenessKey(p))))
	}
	first, later := index(0), index(1)
	b := w.startArmOn(t, conn, proxy, w.config("replica-b"))
	testwait.Receive(t, "partition 0's takeover to send its opening index read", first.Held())
	released()
	if _, ok := testwait.Within(later.Held(), openingReadsWait); !ok {
		t.Fatalf("B started no takeover of partition 1 within %v of its key's delete while partition 0's takeover waited: a round must wait for no earlier round's takeover", openingReadsWait)
	}
	first.Release()
	later.Release()
	w.awaitOwned(t, b.Arm, "B to take both partitions")
}

// (dl20) An owner that drains deletes its liveness key, and the bucket keeps the delete marker for
// the key's age, so the stream's index lists the key while every read of it through the bucket
// answers not found. A contender that finds the key gone reads it again through the bucket and,
// once that read answers not found too, through the guard's reads: the index lists the key, and
// the key's last message, read at the leader, is the delete marker, so the key is absent, and it
// contends with no alert. Replica A owns the partition and drains; replica B reads the marker, takes
// the partition over, and alerts on nothing.
func TestADrainedOwnersDeletedLivenessKeyIsAbsentWithNoAlert(t *testing.T) {
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{})
			a := w.startArm(t, 0, w.config("replica-a"))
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
			cfg := w.config("replica-b")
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
