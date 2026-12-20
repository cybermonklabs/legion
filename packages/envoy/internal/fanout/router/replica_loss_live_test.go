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
// versions of the partition, and holds the answer to each other one just under the delete timeout
// (fanouttest.AnsweredDeleteLate); every delete reaches the stream.
//
// With reads each second and the copy fence's delete losing one answer, the second replica takes
// the router over, sends the delete again, takes the partition over and copies the message within
// 15 s of the renewal. The same holds where the crashed owner left an older copy-fence version of
// the partition below its newest: the takeover stores beside it, and the new owner removes it
// after, its delete losing an answer of its own off the takeover's path. With the mailbox fence's
// delete losing one answer too, the partition takeover stops at that second lost answer, reporting
// NATS unavailable (store.ErrUnavailable), before any copy and with no further delete: a takeover
// that sent the delete again would install the mailbox fence and copy, and report nothing. The
// deletes are then answered again, and its next round takes the partition over, installing both
// fences, and copies the message and one stored after the report, each once. With reads every five
// seconds and one answer lost, the copy lands past the 15 s.
func TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds(t *testing.T) {
	t.Parallel()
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
		// copy-fence and mailbox-fence versions of the partition its proxy drops.
		lostCopy, lostMailbox int
		// leftover says the crashed owner left an older copy-fence version below its newest, as a
		// refresh that stopped before deleting the version it replaced leaves it; the delete of the
		// leftover, which the new owner makes off the takeover's path, loses one answer too.
		leftover bool
		want     int
	}{
		{name: "reads each second, one answer lost", lostCopy: 1, want: resumes},
		{name: "reads each second, a leftover, one answer lost", lostCopy: 1, leftover: true, want: resumes},
		{name: "reads each second, two answers lost", lostCopy: 1, lostMailbox: 1, want: unavailable},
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
			copyFence := fanouttest.LastOn(t, w.leader, bus.Stream, native.CopyFenceSubject(0)).Sequence
			mailboxFence := fanouttest.LastOn(t, w.leader, native.MailboxStream, native.MailboxFenceSubject(0)).Sequence

			renewed := fanouttest.AwaitRenewal(t, w.operator, 0)
			a.crash(t)
			src := w.directMail(t, sid)
			var leftover uint64
			if row.leftover {
				leftover, copyFence = fanouttest.StoreLeftover(t, w.leader, w.operator, bus.Stream, native.CopyFenceSubject(0))
			}
			testwait.Pause(time.Until(renewed.Add(fanouttest.SurvivorStart)))

			cfg := w.config("replica-b", unbounded)
			cfg.ContendEvery = row.contendEvery
			var logs logtest.Recorder
			cfg.Logger = slog.New(&logs)
			_, b := w.startArm(t, 1, cfg)
			lostCopy := fanouttest.LoseDeleteAnswers(b.proxy, bus.Stream, copyFence, row.lostCopy)
			lostMailbox := fanouttest.LoseDeleteAnswers(b.proxy, native.MailboxStream, mailboxFence, row.lostMailbox)
			var lostLeftover *testnats.LostAnswers
			if row.leftover {
				lostLeftover = fanouttest.LoseDeleteAnswers(b.proxy, bus.Stream, leftover, 1)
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
				took := fanouttest.CopiedAt(t, w.leader, mailboxOf(t, sid, ctxN(1)), src).Sub(renewed)
				switch {
				case row.want == resumes && took > fanouttest.ReplicaLossBound:
					t.Fatalf("the partition resumed %v after the lost owner's renewal, past %v", took, fanouttest.ReplicaLossBound)
				case row.want == late && took <= fanouttest.ReplicaLossBound:
					t.Fatalf("the partition resumed %v after the lost owner's renewal, within %v: a contender that reads every 5 s cannot see the loss in time", took, fanouttest.ReplicaLossBound)
				}
				t.Logf("the partition resumed %v after the lost owner's renewal", took)
				if row.leftover {
					testwait.Until(t, "replica B's owner to remove the crashed owner's leftover", func() ([]uint64, bool) {
						got := fanouttest.FenceVersions(t, w.leader, bus.Stream, native.CopyFenceSubject(0))
						return got, len(got) == 1 && got[0] != leftover && got[0] != copyFence
					})
					fanouttest.RequireLost(t, "the leftover's delete", lostLeftover)
				}
			}
		})
	}
}

// While a second replica takes over the router and the only partition of a crashed one, the NATS
// server that leads ENVOY_MAILBOXES' group is lost as a server whose machine is lost is: it goes
// silent, and its connections close later. The routes between the members freeze, which holds the
// other two apart for those seconds too, and the partition takeover's delete of the crashed owner's
// mailbox-fence version, held back until then, goes unanswered, and so does the delete sent again:
// the takeover stops and reports NATS unavailable (store.ErrUnavailable). The server then stops and
// the routes move again. Later attempts fail until the two remaining servers elect a leader; then
// one installs both fences, and the partition resumes copying within 120 s of the silence
// (fanouttest.FenceStreamLossBound). A server stopped while its routes move hands its groups to
// another member before it goes (Server.Stop), so it leaves no window in which a delete goes
// unanswered.
func TestEveryPartitionResumesWithin120SecondsOfLosingAFenceStreamsLeader(t *testing.T) {
	t.Parallel()
	// lost is the member that leads ENVOY_MAILBOXES and stops: the operator, whose connection the
	// test reads through, and replica A connect through member 0, and replica B through member 1.
	const lost = 2
	w := startWorld(t, 1, fanouttest.Options{})
	w.rig.MoveLeader(t, w.operator, native.MailboxStream, lost)
	sid := w.sessionIn(t, "ses_lost_leader", 0)
	w.register(t, sid, ctxN(1), alpha)
	armA, a := w.startArm(t, 0, w.config("replica-a", unbounded))
	testwait.Until(t, "replica A to run the router and the partition", func() (string, bool) {
		owned := armA.Owned()
		return fmt.Sprintf("routing %t, partitions %v", armA.Routing(), owned), armA.Routing() && slices.Equal(owned, []uint32{0})
	})
	w.awaitMarker(t, sid, ctxN(1))
	mailboxFence := fanouttest.LastOn(t, w.leader, native.MailboxStream, native.MailboxFenceSubject(0)).Sequence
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
		s, err := w.operator.Stream(ctx, native.MailboxStream)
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
	took := fanouttest.CopiedAt(t, w.leader, mailboxOf(t, sid, ctxN(1)), src).Sub(lostAt)
	if took > fanouttest.FenceStreamLossBound {
		t.Fatalf("the partition resumed %v after the server that led ENVOY_MAILBOXES went silent, past %v", took, fanouttest.FenceStreamLossBound)
	}
	t.Logf("the partition resumed %v after the server that led ENVOY_MAILBOXES went silent", took)
}

// A replica that runs the router and the only partition crashes right after the partition's owner
// renews its liveness, leaving an older copy-fence version of the partition below its newest, as a
// refresh that stopped before deleting the version it replaced leaves it. A second replica takes
// the router over, and its partition takeover stores its own version beside both and crashes before
// it deletes the crashed owner's newest, the version it replaced, which leaves three versions. A
// third replica takes the router over once the second's router key ages out, and its partition
// takeover deletes the oldest version before it stores: held at its delete of the second replica's
// version, the one it replaced, the copy fence holds the crashed owner's newest, the second
// replica's and its own, three, never four. It copies a message stored after the first crash within
// 120 s of that owner's renewal (fanouttest.ContenderCrashBound), and once its owner has removed its
// leftovers the copy fence holds its version alone: no cleanup deletes the current one.
func TestATakeoverAfterAContenderCrashedMidTakeoverResumesWithin120Seconds(t *testing.T) {
	t.Parallel()
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_twice", 0)
	w.register(t, sid, ctxN(1), alpha)
	armA, a := w.startArm(t, 0, w.config("replica-a", unbounded))
	testwait.Until(t, "replica A to run the router and the partition", func() (string, bool) {
		owned := armA.Owned()
		return fmt.Sprintf("routing %t, partitions %v", armA.Routing(), owned), armA.Routing() && slices.Equal(owned, []uint32{0})
	})
	w.awaitMarker(t, sid, ctxN(1))
	renewed := fanouttest.AwaitRenewal(t, w.operator, 0)
	a.crash(t)
	src := w.directMail(t, sid)
	_, newest := fanouttest.StoreLeftover(t, w.leader, w.operator, bus.Stream, native.CopyFenceSubject(0))

	cfgB := w.config("replica-b", unbounded)
	cfgB.ContendEvery = 0
	_, b := w.startArm(t, 1, cfgB)
	heldB := fanouttest.HoldDelete(b.proxy, bus.Stream, newest)
	testwait.Receive(t, "replica B's delete of the version its partition install replaced", heldB.Held())
	three := fanouttest.FenceVersions(t, w.leader, bus.Stream, native.CopyFenceSubject(0))
	if len(three) != 3 {
		t.Fatalf("the copy fence holds versions at %v once replica B stored its own, want three: A's two and B's", three)
	}
	b.crash(t)

	cfgC := w.config("replica-c", unbounded)
	cfgC.ContendEvery = 0
	_, c := w.startArm(t, 2, cfgC)
	heldC := fanouttest.HoldDelete(c.proxy, bus.Stream, three[2])
	testwait.Receive(t, "replica C's delete of replica B's version, the one it replaced", heldC.Held())
	during := fanouttest.FenceVersions(t, w.leader, bus.Stream, native.CopyFenceSubject(0))
	if len(during) != 3 || during[0] != newest || during[1] != three[2] {
		t.Fatalf("the copy fence holds versions at %v while replica C deletes the one it replaced, want A's newest at %d, B's at %d and C's: three, never four", during, newest, three[2])
	}
	heldC.Release()

	w.awaitCopies(t, "after replica C's takeover", sid, ctxN(1), src)
	took := fanouttest.CopiedAt(t, w.leader, mailboxOf(t, sid, ctxN(1)), src).Sub(renewed)
	if took > fanouttest.ContenderCrashBound {
		t.Fatalf("the partition resumed %v after the lost owner's renewal, past %v", took, fanouttest.ContenderCrashBound)
	}
	t.Logf("the partition resumed %v after the lost owner's renewal", took)
	testwait.Until(t, "replica C's owner to remove its leftovers", func() ([]uint64, bool) {
		got := fanouttest.FenceVersions(t, w.leader, bus.Stream, native.CopyFenceSubject(0))
		return got, len(got) == 1 && got[0] == during[2]
	})
}
