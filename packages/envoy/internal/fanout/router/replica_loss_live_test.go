//go:build natslive

package router_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A replica that runs the router and the only partition crashes right after the partition's owner
// renews its liveness, leaving both keys to age out: the router's, renewed no later, goes no later
// than the partition's. A direct message to the partition's session is stored once the replica has
// gone. A second replica starts fanouttest.SurvivorStart after the renewal, so that its read finds
// the partition's key gone as late as its read interval allows: 10.9 s after the renewal with reads
// each second, its default, and 14.9 s with reads every five seconds, as a five-second default
// would read. Its proxy drops the answers to some of its deletes of the crashed owner's fence
// versions of the partition, and, in a row that weighs the time a takeover takes, holds each other
// delete or its answer 0.6 s, just under the delete timeout (fanouttest.AnsweredDeleteLate); every
// delete reaches the stream. In a row that must resume within 15 s, its proxy also adds 45 ms to
// each round trip, as the benchmark rig's link does (fanouttest.TakeoverRoundTrip).
//
// With reads each second and two answers lost, one to each fence's delete, the second replica takes
// the router over, sends each delete again, takes the partition over and copies the message within
// 15 s of the renewal. So it does where the crashed owner left an older copy-fence version of the
// partition below its newest and that leftover's delete loses an answer: the partition takeover
// deletes the leftover before it stores, and while that delete is held the copy fence holds the
// crashed owner's two versions alone, never three. With a third answer lost, the partition takeover
// stops there, reporting NATS unavailable (store.ErrUnavailable), before any copy and with no
// further delete: a takeover that sent the delete again would install the mailbox fence and copy,
// and report nothing. So it does where the stream answers the copy fence's delete twice at 0.75 s,
// past the timeout (fanouttest.SlowDeleteAnswer), and the mailbox fence's delete loses its answer:
// both slow answers count as lost. The deletes are then answered again, and its next round takes
// the partition over within 120 s of the renewal (fanouttest.RetryBound), installing both fences,
// and copies the message and one stored after the report, each once. With reads every five seconds
// and one answer lost, the copy lands past the 15 s. Each takeover leaves each fence holding its
// own version alone: no delete takes the current one.
func TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds(t *testing.T) {
	t.Parallel()
	t.Run("four partitions, two answers lost per takeover", testFourPartitionsResumeTogether)
	const (
		resumes = iota
		unavailable
		late
	)
	for _, row := range []struct {
		name string
		// contendEvery is the second replica's ContendEvery, 0 for the arm's default.
		contendEvery time.Duration
		// lostCopy and lostMailbox are how many answers to its deletes of the crashed owner's
		// copy-fence and mailbox-fence versions of the partition its proxy drops, and slowCopy how
		// many answers to its deletes of the copy-fence version its proxy holds
		// fanouttest.SlowDeleteAnswer.
		lostCopy, lostMailbox, slowCopy int
		// leftover says the crashed owner left an older copy-fence version below its newest, as a
		// refresh that stopped before deleting the version it replaced leaves it, and the proxy
		// drops one answer to its delete.
		leftover bool
		want     int
	}{
		{name: "reads each second, two answers lost", lostCopy: 1, lostMailbox: 1, want: resumes},
		{name: "reads each second, a leftover, one answer lost", leftover: true, want: resumes},
		{name: "reads each second, three answers lost", lostCopy: 2, lostMailbox: 1, want: unavailable},
		{name: "reads each second, two slow answers and one lost", slowCopy: 2, lostMailbox: 1, want: unavailable},
		{name: "reads every five seconds, one answer lost", contendEvery: 5 * time.Second, lostCopy: 1, want: late},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startWorld(t, 1, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_loss", 0)
			w.register(t, sid, ctxN(1), alpha)
			armA, a := w.startArm(t, 0, w.config("replica-a", unbounded))
			testwait.Until(t, "replica A to run the router and the partition", func() (string, bool) {
				owned := armA.Owned()
				return fmt.Sprintf("routing %t, partitions %v", armA.Routing(), owned), armA.Routing() && slices.Equal(owned, []uint32{0})
			})
			w.awaitMarker(t, sid, ctxN(1))
			copyFence := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(0)).Sequence
			mailboxFence := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(0)).Sequence

			renewed := fanouttest.AwaitRenewal(t, w.ops, 0)
			a.crash(t)
			src := w.directMail(t, sid)
			var leftover uint64
			if row.leftover {
				leftover, copyFence = fanouttest.StoreLeftover(t, w.ops.Leader(bus.Stream), w.ops.JetStream(bus.Stream), bus.Stream, native.CopyFenceSubject(0))
			}
			testwait.Pause(time.Until(renewed.Add(fanouttest.SurvivorStart)))

			cfg := w.config("replica-b", unbounded)
			cfg.ContendEvery = row.contendEvery
			var logs logtest.Recorder
			cfg.Logger = slog.New(&logs)
			_, b := w.startArm(t, 1, cfg)
			if row.want == resumes {
				b.proxy.SetLatency(fanouttest.TakeoverRoundTrip)
			}
			// A row that weighs where the takeover stops passes every answer after the ones it
			// drops or slows on at once, so a slow machine adds no loss of its own.
			lose := fanouttest.LoseDeleteAnswers
			if row.want == unavailable {
				lose = fanouttest.LoseDeleteAnswersOnly
			}
			var lostCopy *testnats.LostAnswers
			if row.slowCopy > 0 {
				lostCopy = fanouttest.SlowDeleteAnswers(b.proxy, bus.Stream, copyFence, row.slowCopy)
			} else {
				lostCopy = lose(b.proxy, bus.Stream, copyFence, row.lostCopy)
			}
			lostMailbox := lose(b.proxy, native.MailboxStream, mailboxFence, row.lostMailbox)
			var lostLeftover *testnats.LostAnswers
			if row.leftover {
				lostLeftover = fanouttest.LoseDeleteAnswers(b.proxy, bus.Stream, leftover, 1)
				held := fanouttest.HoldDelete(b.proxy, bus.Stream, leftover)
				fanouttest.AwaitLeftoverDelete(t, w.ops.Leader(bus.Stream), held, bus.Stream, native.CopyFenceSubject(0), leftover, copyFence)
			}

			switch row.want {
			case unavailable:
				reported := testwait.Until(t, "replica B's partition takeover to report NATS unavailable", func() (error, bool) {
					err := fanouttest.Unavailable(logs.Records())
					return err, err != nil
				})
				if n := lostMailbox.Requests(); n != 1 {
					t.Fatalf("replica B sent its delete of the mailbox fence's version %d times in the attempt that stopped at it, want once: a stopped attempt sends no further delete", n)
				}
				if got := w.copiedSources(t, sid, ctxN(1)); len(got) != 0 {
					t.Fatalf("replica B copied %v by the time its partition takeover reported %v, want no copy before it reports", got, reported)
				}
				fanouttest.RequireLost(t, "the copy fence's delete", lostCopy)
				fanouttest.RequireLost(t, "the mailbox fence's delete", lostMailbox)
				t.Logf("replica B's partition takeover reported %v", reported)
				next := w.directMail(t, sid)
				w.awaitCopies(t, "once the deletes are answered again", sid, ctxN(1), src, next)
			default:
				w.awaitCopies(t, "after replica B's takeover", sid, ctxN(1), src)
				fanouttest.RequireLost(t, "the copy fence's delete", lostCopy)
				fanouttest.RequireLost(t, "the mailbox fence's delete", lostMailbox)
				if row.leftover {
					fanouttest.RequireLost(t, "the leftover's delete", lostLeftover)
				}
			}
			took := fanouttest.CopiedAt(t, w.ops.Leader(native.MailboxStream), mailboxOf(t, sid, ctxN(1)), src).Sub(renewed)
			switch {
			case row.want == resumes && took > fanouttest.ReplicaLossBound:
				t.Fatalf("the partition resumed %v after the lost owner's renewal, past %v", took, fanouttest.ReplicaLossBound)
			case row.want == unavailable && took > fanouttest.RetryBound:
				t.Fatalf("the partition resumed %v after the lost owner's renewal, past %v", took, fanouttest.RetryBound)
			case row.want == late && took <= fanouttest.ReplicaLossBound:
				t.Fatalf("the partition resumed %v after the lost owner's renewal, within %v: a contender that reads every 5 s cannot see the loss in time", took, fanouttest.ReplicaLossBound)
			}
			t.Logf("the partition resumed %v after the lost owner's renewal", took)
			fanouttest.RequireNewVersionAlone(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(0), copyFence)
			fanouttest.RequireNewVersionAlone(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(0), mailboxFence)
		})
	}
}

func testFourPartitionsResumeTogether(t *testing.T) {
	const partitions = 4
	w := startWorld(t, partitions, fanouttest.Options{})
	var sessions [partitions]string
	for p := range uint32(partitions) {
		sessions[p] = w.sessionIn(t, fmt.Sprintf("ses_four_%d", p), p)
		w.register(t, sessions[p], ctxN(1), alpha)
	}
	armA, a := w.startArm(t, 0, w.config("replica-a", unbounded))
	w.awaitAll(t, armA, "replica A to run the router and all four partitions")
	for _, sid := range sessions {
		w.awaitMarker(t, sid, ctxN(1))
	}
	var copyFences, mailboxFences [partitions]uint64
	for p := range uint32(partitions) {
		copyFences[p] = fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(uint64(p))).Sequence
		mailboxFences[p] = fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(uint64(p))).Sequence
	}
	// Every key ages out at once, so B finds the router's and all four partitions' gone at one
	// read, and only how its takeovers run decides when each partition resumes.
	fanouttest.RenewTogether(t, w.ops, a.proxy, store.RouterSlot, 0, 1, 2, 3)
	a.crash(t)
	var renewed [partitions]time.Time
	var sources [partitions]uint64
	var earliest time.Time
	for p := range uint32(partitions) {
		renewed[p] = fanouttest.LastOn(t, w.ops.Leader(fanouttest.LivenessStream), fanouttest.LivenessStream,
			fanouttest.LivenessSubject(store.LivenessKey(p))).Time
		if earliest.IsZero() || renewed[p].Before(earliest) {
			earliest = renewed[p]
		}
		sources[p] = w.directMail(t, sessions[p])
	}
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	var lostCopy, lostMailbox [partitions]*testnats.LostAnswers
	for p := range uint32(partitions) {
		lostCopy[p] = fanouttest.LoseDeleteAnswers(proxy, bus.Stream, copyFences[p], 1)
		lostMailbox[p] = fanouttest.LoseDeleteAnswers(proxy, native.MailboxStream, mailboxFences[p], 1)
	}
	testwait.Pause(time.Until(earliest.Add(fanouttest.SurvivorStart)))
	cfg := w.config("replica-b", unbounded)
	cfg.ContendEvery = 0
	armB, _ := w.startArmOn(t, conn, proxy, cfg)
	for p, sid := range sessions {
		w.awaitCopies(t, "after the four-partition takeover", sid, ctxN(1), sources[p])
	}
	fanouttest.RequireGoneAtOneRead(t, trace.Exchanges(), store.RouterSlot, 0, 1, 2, 3)
	for p, sid := range sessions {
		took := fanouttest.CopiedAt(t, w.ops.Leader(native.MailboxStream), mailboxOf(t, sid, ctxN(1)), sources[p]).Sub(renewed[p])
		if took > fanouttest.ReplicaLossBound {
			t.Fatalf("partition %d resumed %v after its last renewal, past %v: the takeovers must run together", p, took, fanouttest.ReplicaLossBound)
		}
		t.Logf("partition %d resumed %v after its last renewal", p, took)
		fanouttest.RequireLost(t, "the partition's copy-fence delete", lostCopy[p])
		fanouttest.RequireLost(t, "the partition's mailbox-fence delete", lostMailbox[p])
		fanouttest.RequireNewVersionAlone(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(uint64(p)), copyFences[p])
		fanouttest.RequireNewVersionAlone(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(uint64(p)), mailboxFences[p])
	}
	w.awaitAll(t, armB, "replica B to run the router and all four partitions")
}

// While a second replica takes over the router and the only partition of a crashed one, the NATS
// server that leads ENVOY_MAILBOXES' group is lost as a server whose machine is lost is: it goes
// silent, and its connections close later. The routes between the members freeze, which holds the
// other two apart for those seconds too, and the partition takeover's delete of the crashed owner's
// mailbox-fence version, held back until then, goes unanswered, and so do the two deletes sent
// again: the takeover stops and reports NATS unavailable (store.ErrUnavailable). The server then
// stops and the routes move again. Later attempts fail until the two remaining servers elect a
// leader; then one installs both fences, and the partition resumes copying within 120 s of the
// silence (fanouttest.FenceStreamLossBound). A server stopped while its routes move hands its
// groups to another member before it goes (Server.Stop), so it leaves no window in which a delete
// goes unanswered.
func TestEveryPartitionResumesWithin120SecondsOfLosingAFenceStreamsLeader(t *testing.T) {
	t.Parallel()
	// lost is the member that leads ENVOY_MAILBOXES and stops: the operator, whose connection the
	// test reads through, and replica A connect through member 0, and replica B through member 1.
	const lost = 2
	w := startWorld(t, 1, fanouttest.Options{})
	w.rig.MoveLeader(t, w.ops.JetStream(native.MailboxStream), native.MailboxStream, lost)
	sid := w.sessionIn(t, "ses_lost_leader", 0)
	w.register(t, sid, ctxN(1), alpha)
	armA, a := w.startArm(t, 0, w.config("replica-a", unbounded))
	testwait.Until(t, "replica A to run the router and the partition", func() (string, bool) {
		owned := armA.Owned()
		return fmt.Sprintf("routing %t, partitions %v", armA.Routing(), owned), armA.Routing() && slices.Equal(owned, []uint32{0})
	})
	w.awaitMarker(t, sid, ctxN(1))
	mailboxFence := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(0)).Sequence
	a.crash(t)
	src := w.directMail(t, sid)

	cfg := w.config("replica-b", unbounded)
	cfg.ContendEvery = 0
	var logs logtest.Recorder
	cfg.Logger = slog.New(&logs)
	_, b := w.startArm(t, 1, cfg)
	held := fanouttest.HoldDelete(b.proxy, native.MailboxStream, mailboxFence)
	testwait.Receive(t, "replica B's delete of the crashed owner's mailbox-fence version", held.Held())
	thaw := w.rig.FreezeRoutes(t)
	lostAt := time.Now()
	held.Release()
	reported := testwait.Until(t, "replica B's partition takeover to report NATS unavailable", func() (error, bool) {
		err := fanouttest.Unavailable(logs.Records())
		return err, err != nil
	})
	t.Logf("replica B's partition takeover reported %v", reported)
	w.rig.Servers[lost].Stop(t)
	thaw()
	testwait.Until(t, "ENVOY_MAILBOXES to have a leader again", func() (string, bool) {
		// A read sent across the election can draw no answer, so each waits two seconds at most.
		ctx, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
		defer cancel()
		s, err := w.ops.JetStream(native.MailboxStream).Stream(ctx, native.MailboxStream)
		if err != nil {
			return err.Error(), false
		}
		cluster := s.CachedInfo().Cluster
		if cluster == nil {
			return "no cluster information", false
		}
		return cluster.Leader, cluster.Leader != "" && cluster.Leader != w.rig.Name(lost)
	})
	w.awaitCopies(t, "once ENVOY_MAILBOXES has a leader again", sid, ctxN(1), src)
	took := fanouttest.CopiedAt(t, w.ops.Leader(native.MailboxStream), mailboxOf(t, sid, ctxN(1)), src).Sub(lostAt)
	if took > fanouttest.FenceStreamLossBound {
		t.Fatalf("the partition resumed %v after the server that led ENVOY_MAILBOXES went silent, past %v", took, fanouttest.FenceStreamLossBound)
	}
	t.Logf("the partition resumed %v after the server that led ENVOY_MAILBOXES went silent", took)
}
