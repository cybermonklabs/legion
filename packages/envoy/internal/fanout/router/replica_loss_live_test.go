//go:build natslive

package router_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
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
// renews its liveness, leaving both keys to age out, and a direct message to the partition's
// session is stored once the replica has gone. A second replica starts fanouttest.SurvivorStart
// after the later of the partition's and the router's last renewals, so that its read finds the
// later key gone as late as its read interval allows: 10.9 s after that renewal with reads each
// second, its default, and 14.9 s with reads every five seconds, as a five-second default would
// read. Its storage connection is traced, and its
// proxy adds 45 ms to each round trip, as the benchmark rig's link does
// (fanouttest.TakeoverRoundTrip). The takeovers delete no copy-fence version. Its proxy drops the
// answers to some of its deletes of the crashed owner's mailbox-fence versions of the partition and
// holds each other answer 0.6 s, just under the delete timeout (fanouttest.AnsweredDeleteLate);
// every delete reaches the stream. The partition's first copy waits for both takeovers, so it is
// timed from the later of the last renewals of the partition's key and the router's.
//
// With reads each second, the second replica takes the router over, and its partition takeover
// leaves the crashed owner's newest mailbox-fence version, which its store replaced, until its first
// copy is stored, and copies the message within 15 s of the renewals; its cleanup then deletes that
// version, and where the answer to that delete is lost, its next attempt reads the version at
// the leader, finds it gone and sends that delete no more. So it does where the crashed owner left
// an older mailbox-fence version of the partition below its newest and the first answer to that
// leftover's delete is lost: the partition takeover deletes the leftover before its store, sending
// it again, and while that delete is held the fence holds the crashed owner's two versions alone,
// never three. With the leftover delete's answer lost twice, the partition takeover stops there,
// reporting NATS unavailable (store.ErrUnavailable), before any store of its own, any copy and any
// further delete. So it does where the stream answers that delete twice at 0.75 s, past the timeout
// (fanouttest.SlowDeleteAnswer): both slow answers count as lost. The deletes are then answered at
// once, and a later round takes the partition over within 120 s of the renewals
// (fanouttest.RetryBound) and copies the message and one stored after the report, each once. With
// reads every five seconds, the copy lands past the 15 s. In each row the survivor's trace shows
// when it found each key gone and when each takeover started, the delete of the replaced version is
// sent only once the first copy is answered, and once where its answer is lost, the mailbox fence
// holds at most two versions at every read and the new owner's alone once the cleanup has ended,
// and the copy fence keeps the crashed owner's version below the new owner's.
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
		// leftover says the crashed owner left an older mailbox-fence version of the partition below
		// its newest, as a refresh that stopped before deleting the version it replaced leaves it.
		leftover bool
		// lostLeftover and lostReplaced are how many answers to the partition takeover's deletes of
		// the leftover and of the version its store replaced the proxy drops, and slowLeftover how
		// many answers to its deletes of the leftover it holds fanouttest.SlowDeleteAnswer.
		lostLeftover, lostReplaced, slowLeftover int
		want                                     int
	}{
		{name: "reads each second, one answer lost", lostReplaced: 1, want: resumes},
		{name: "reads each second, a leftover, one answer lost", leftover: true, lostLeftover: 1, want: resumes},
		{name: "reads each second, a leftover, two answers lost", leftover: true, lostLeftover: 2, want: unavailable},
		{name: "reads each second, a leftover, two slow answers", leftover: true, slowLeftover: 2, want: unavailable},
		{name: "reads every five seconds, one answer lost", contendEvery: 5 * time.Second, lostReplaced: 1, want: late},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startWorld(t, 1, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_loss", 0)
			w.register(t, sid, ctxN(1), alpha)
			armA, a := w.startArm(t, 0, w.config("replica-a"))
			testwait.Until(t, "replica A to run the router and the partition", func() (string, bool) {
				owned := armA.Owned()
				return fmt.Sprintf("routing %t, partitions %v", armA.Routing(), owned), armA.Routing() && slices.Equal(owned, []uint32{0})
			})
			w.awaitMarker(t, sid, ctxN(1))
			mailboxes := w.ops.Leader(native.MailboxStream)
			copyFence := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(0)).Sequence
			mailboxFence := fanouttest.LastOn(t, mailboxes, native.MailboxStream, native.MailboxFenceSubject(0)).Sequence

			fanouttest.AwaitRenewal(t, w.ops, 0)
			a.crash(t)
			renewed := map[uint32]time.Time{0: fanouttest.LastRenewal(t, w.ops, 0), store.RouterSlot: fanouttest.LastRenewal(t, w.ops, store.RouterSlot)}
			from := latest(renewed[0], renewed[store.RouterSlot])
			src := w.directMail(t, sid)
			var leftover uint64
			if row.leftover {
				leftover, mailboxFence = fanouttest.StoreLeftover(t, mailboxes, w.ops.JetStream(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(0))
			}
			testwait.Pause(time.Until(from.Add(fanouttest.SurvivorStart)))

			cfg := w.config("replica-b")
			cfg.ContendEvery = row.contendEvery
			var logs logtest.Recorder
			cfg.Logger = slog.New(&logs)
			trace := &fanouttest.SocketTrace{}
			conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
			w.startArmOn(t, conn, proxy, cfg)
			proxy.SetLatency(fanouttest.TakeoverRoundTrip)
			// A row that weighs where the takeover stops passes every answer after the ones it drops
			// or slows on at once, so a slow machine adds no loss of its own.
			lose := fanouttest.LoseDeleteAnswers
			if row.want == unavailable {
				lose = fanouttest.LoseDeleteAnswersOnly
			}
			lostReplaced := lose(proxy, native.MailboxStream, mailboxFence, row.lostReplaced)
			var lostLeftover *testnats.LostAnswers
			if row.leftover {
				if row.slowLeftover > 0 {
					lostLeftover = fanouttest.SlowDeleteAnswers(proxy, native.MailboxStream, leftover, row.slowLeftover)
				} else {
					lostLeftover = lose(proxy, native.MailboxStream, leftover, row.lostLeftover)
				}
			}
			if row.leftover && row.want == resumes {
				held := fanouttest.HoldDelete(proxy, native.MailboxStream, leftover)
				fanouttest.AwaitLeftoverDelete(t, mailboxes, held, native.MailboxStream, native.MailboxFenceSubject(0), leftover, mailboxFence)
			}

			if row.want == unavailable {
				reported := testwait.Until(t, "replica B's partition takeover to report NATS unavailable, or to copy", func() (error, bool) {
					err := fanouttest.Unavailable(logs.Records())
					return err, err != nil || len(w.copiedSources(t, sid, ctxN(1))) > 0
				})
				if reported == nil {
					t.Fatalf("replica B copied %v with no report of NATS unavailable", w.copiedSources(t, sid, ctxN(1)))
				}
				if n := lostLeftover.Requests(); n != 2 {
					t.Fatalf("replica B sent its delete of the leftover %d times in the attempt that stopped at it, want twice: a stopped attempt sends no further delete", n)
				}
				if n := lostReplaced.Requests(); n != 0 {
					t.Fatalf("replica B sent %d deletes of the crashed owner's newest mailbox-fence version in the attempt that stopped at the leftover, want none", n)
				}
				// The deletes reached the stream though their answers were lost, so the leftover may be
				// gone; no version of B's may be stored.
				if got := fanouttest.FenceVersions(t, mailboxes, native.MailboxStream, native.MailboxFenceSubject(0)); len(got) == 0 || got[len(got)-1] != mailboxFence {
					t.Fatalf("the mailbox fence holds versions at %v once replica B's partition takeover reported %v, want the crashed owner's newest at %d last and none of B's", got, reported, mailboxFence)
				}
				if got := w.copiedSources(t, sid, ctxN(1)); len(got) != 0 {
					t.Fatalf("replica B copied %v by the time its partition takeover reported %v, want no copy before it reports", got, reported)
				}
				testwait.Receive(t, "the proxy to drop or slow each answer to the leftover's delete it was to", lostLeftover.Lost())
				t.Logf("replica B's partition takeover reported %v", reported)
				next := w.directMail(t, sid)
				w.awaitCopies(t, "once the deletes are answered again", sid, ctxN(1), src, next)
			} else {
				w.awaitCopies(t, "after replica B's takeover", sid, ctxN(1), src)
				if row.leftover {
					fanouttest.RequireLost(t, "the leftover's delete", lostLeftover)
				}
			}
			mailbox := mailboxOf(t, sid, ctxN(1))
			took := fanouttest.CopiedAt(t, mailboxes, mailbox, src).Sub(from)
			switch {
			case row.want == resumes && took > fanouttest.ReplicaLossBound:
				t.Fatalf("the partition resumed %v after the later of the lost owners' renewals, past %v", took, fanouttest.ReplicaLossBound)
			case row.want == unavailable && took > fanouttest.RetryBound:
				t.Fatalf("the partition resumed %v after the later of the lost owners' renewals, past %v", took, fanouttest.RetryBound)
			case row.want == late && took <= fanouttest.ReplicaLossBound:
				t.Fatalf("the partition resumed %v after the later of the lost owners' renewals, within %v: a contender that reads every 5 s cannot see the loss in time", took, fanouttest.ReplicaLossBound)
			}
			t.Logf("the partition resumed %v after the later of the lost owners' renewals", took)

			fanouttest.AwaitNewVersionAlone(t, mailboxes, native.MailboxFenceSubject(0), mailboxFence)
			testwait.Receive(t, "the proxy to drop each answer to the replaced version's delete it was to drop", lostReplaced.Lost())
			if row.lostReplaced > 0 {
				fanouttest.AwaitReplacedDeletedOnce(t, trace, native.MailboxFenceSubject(0), mailboxFence)
			}
			exchanges := trace.Exchanges()
			window := fanouttest.TakeoverWindow(t, exchanges, 0, mailbox, src)
			fanouttest.RequireReplacedDeletedAfterTheFirstCopy(t, exchanges, window, mailboxFence)
			fanouttest.LogTakeovers(t, exchanges, renewed)
			if row.want == resumes && row.leftover {
				t.Logf("replica B's requests from the liveness read that found the partition's key gone to its first copy:\n%s", fanouttest.DescribeTakeover(window))
			}
			if sent := fanouttest.Deletes(exchanges, bus.Stream); len(sent) != 0 {
				t.Fatalf("replica B sent %d deletes into %s, want none: the copy fence deletes nothing", len(sent), bus.Stream)
			}
			fanouttest.RequireCopyFenceKept(t, w.ops.Leader(bus.Stream), native.CopyFenceSubject(0), copyFence)
		})
	}
}

// latest is the latest of times.
func latest(times ...time.Time) time.Time {
	var at time.Time
	for _, renewal := range times {
		if renewal.After(at) {
			at = renewal
		}
	}
	return at
}

// A replica that runs the router and four partitions: the survivor starts first and reads their
// liveness keys and the router's each second, and the five keys are renewed together in one burst
// timed from the pace of its reads, so they age out between two of its reads, well before the later
// one, and the survivor finds all five gone at that read, which the test asserts. The replica then
// crashes, and each partition's crashed owner leaves a leftover mailbox-fence version. Each
// partition takeover deletes its leftover before its store, losing the first answer, and the
// version its store replaced after its first copy, losing the first answer too; each later answer
// is held 0.6 s. Each partition resumes within 15 s of the later of its own key's last renewal and
// the router's, so the takeovers run together.
func testFourPartitionsResumeTogether(t *testing.T) {
	const partitions = 4
	w := startWorld(t, partitions, fanouttest.Options{})
	var sessions [partitions]string
	for p := range uint32(partitions) {
		sessions[p] = w.sessionIn(t, fmt.Sprintf("ses_four_%d", p), p)
		w.register(t, sessions[p], ctxN(1), alpha)
	}
	armA, a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitAll(t, armA, "replica A to run the router and all four partitions")
	for _, sid := range sessions {
		w.awaitMarker(t, sid, ctxN(1))
	}
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	cfg := w.config("replica-b")
	cfg.ContendEvery = 0
	armB, _ := w.startArmOn(t, conn, proxy, cfg)
	proxy.SetLatency(fanouttest.TakeoverRoundTrip)
	fanouttest.RenewTogether(t, w.ops, a.proxy, trace, store.RouterSlot, 0, 1, 2, 3)
	a.crash(t)
	mailboxes := w.ops.Leader(native.MailboxStream)
	var copyFences, leftovers, newest [partitions]uint64
	renewed := map[uint32]time.Time{store.RouterSlot: fanouttest.LastRenewal(t, w.ops, store.RouterSlot)}
	var sources [partitions]uint64
	var lostLeftover, lostReplaced [partitions]*testnats.LostAnswers
	var labels []fanouttest.Label
	for p := range uint32(partitions) {
		copyFences[p] = fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(uint64(p))).Sequence
		leftovers[p], newest[p] = fanouttest.StoreLeftover(t, mailboxes, w.ops.JetStream(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(uint64(p)))
		lostLeftover[p] = fanouttest.LoseDeleteAnswers(proxy, native.MailboxStream, leftovers[p], 1)
		lostReplaced[p] = fanouttest.LoseDeleteAnswers(proxy, native.MailboxStream, newest[p], 1)
		renewed[p] = fanouttest.LastRenewal(t, w.ops, p)
		sources[p] = w.directMail(t, sessions[p])
		labels = append(labels, fanouttest.DeleteLabels(fmt.Sprint(p), leftovers[p], newest[p])...)
		labels = append(labels, fanouttest.Label{Fragment: mailboxOf(t, sessions[p], ctxN(1)), Partition: fmt.Sprint(p)})
	}
	for p, sid := range sessions {
		w.awaitCopies(t, "after the four-partition takeover", sid, ctxN(1), sources[p])
	}
	fanouttest.RequireGoneAtOneRead(t, trace.Exchanges(), store.RouterSlot, 0, 1, 2, 3)
	var slow error
	for p, sid := range sessions {
		from := latest(renewed[uint32(p)], renewed[store.RouterSlot])
		took := fanouttest.CopiedAt(t, mailboxes, mailboxOf(t, sid, ctxN(1)), sources[p]).Sub(from)
		t.Logf("partition %d resumed %v after the later of its last renewal and the router's", p, took)
		if took > fanouttest.ReplicaLossBound && slow == nil {
			slow = fmt.Errorf("partition %d resumed %v after the later of its last renewal and the router's, past %v: the takeovers must run together", p, took, fanouttest.ReplicaLossBound)
		}
	}
	for p := range uint32(partitions) {
		fanouttest.AwaitNewVersionAlone(t, mailboxes, native.MailboxFenceSubject(uint64(p)), newest[p])
		testwait.Receive(t, fmt.Sprintf("the proxy to drop the answer to partition %d's replaced-version delete", p), lostReplaced[p].Lost())
	}
	exchanges := trace.Exchanges()
	fanouttest.LogTakeovers(t, exchanges, renewed)
	var windows [partitions][]fanouttest.Exchange
	for p, sid := range sessions {
		windows[p] = fanouttest.TakeoverWindow(t, exchanges, uint32(p), mailboxOf(t, sid, ctxN(1)), sources[p])
	}
	t.Logf("replica B's requests from the liveness read that found partition 0's key gone to its first copy there:\n%s", fanouttest.DescribeTakeover(windows[0], labels...))
	if slow != nil {
		t.Fatal(slow)
	}
	for p := range partitions {
		fanouttest.RequireReplacedDeletedAfterTheFirstCopy(t, exchanges, windows[p], newest[p])
		fanouttest.RequireLost(t, "the partition's leftover delete", lostLeftover[p])
		fanouttest.RequireCopyFenceKept(t, w.ops.Leader(bus.Stream), native.CopyFenceSubject(uint64(p)), copyFences[p])
	}
	if sent := fanouttest.Deletes(exchanges, bus.Stream); len(sent) != 0 {
		t.Fatalf("replica B sent %d deletes into %s, want none: the copy fence deletes nothing", len(sent), bus.Stream)
	}
	w.awaitAll(t, armB, "replica B to run the router and all four partitions")
}

// While a second replica takes over the router and the only partition of a crashed one, the NATS
// server that leads ENVOY_MAILBOXES' group is lost as a server whose machine is lost is: it goes
// silent, and its connections close later. The routes between the members freeze, which holds the
// other two apart for those seconds too, and the partition takeover's delete of the crashed owner's
// leftover mailbox-fence version, held back until then, goes unanswered, and so does the delete
// sent again: the takeover stops and reports NATS unavailable (store.ErrUnavailable). The server
// then stops and the routes move again. Later attempts fail until the two remaining servers elect a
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
	armA, a := w.startArm(t, 0, w.config("replica-a"))
	testwait.Until(t, "replica A to run the router and the partition", func() (string, bool) {
		owned := armA.Owned()
		return fmt.Sprintf("routing %t, partitions %v", armA.Routing(), owned), armA.Routing() && slices.Equal(owned, []uint32{0})
	})
	w.awaitMarker(t, sid, ctxN(1))
	a.crash(t)
	src := w.directMail(t, sid)
	leftover, _ := fanouttest.StoreLeftover(t, w.ops.Leader(native.MailboxStream), w.ops.JetStream(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(0))

	cfg := w.config("replica-b")
	cfg.ContendEvery = 0
	var logs logtest.Recorder
	cfg.Logger = slog.New(&logs)
	_, b := w.startArm(t, 1, cfg)
	held := fanouttest.HoldDelete(b.proxy, native.MailboxStream, leftover)
	testwait.Receive(t, "replica B's delete of the crashed owner's leftover mailbox-fence version", held.Held())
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

// agedOutAge is how long ENVOY_NOTIFICATIONS keeps each message in an aged-out copy-fence case.
const agedOutAge = 8 * time.Second

// awaitLeft waits until ENVOY_NOTIFICATIONS' first sequence, read at its leader through leader, is
// past seq, or ctx ends; it answers whether the first read found seq still held. It reads without a
// test, from the takeover's own goroutine (scan.Config.AfterOwnerKey).
func awaitLeft(ctx context.Context, leader *bus.Client, seq uint64) (held bool, err error) {
	for first := true; ; first = false {
		status, err := leader.StreamStatus(ctx, bus.Stream, "")
		if err != nil {
			return false, err
		}
		if status.FirstSequence > seq {
			return held, nil
		}
		held = held || first
		select {
		case <-ctx.Done():
			return held, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// A replica that runs the router and both partitions crashes, and partition 1's copy fence leaves
// ENVOY_NOTIFICATIONS by age, the stream keeping each message agedOutAge, before a second replica
// takes the router and the partition over. The crashed owner copied the direct mail at s1 and
// committed its checkpoint past it. The mail at s3 is stored 3 s after the crash, so it is in the
// stream when the partition takeover writes the owner key, and leaves by age before the takeover's
// first read of the stream's first sequence: the test holds the takeover right after that write
// until s3 has left (scan.Config.AfterOwnerKey), and then stores the mail at s4. Each mail above
// the committed checkpoint is copied once, or is covered by the retention marker of the first
// sequence past the checkpoint before any copy of a later mail: s3 by the marker, s4 copied; and
// the takeover never stops at a source that left by age (store.ErrLeftByAge). The mail at s1, at
// or below the checkpoint, keeps its one copy, and no gap marker names it.
func TestATakeoverAfterTheCopyFenceAgedOutCopiesOrMarksEachSourceAboveTheCheckpoint(t *testing.T) {
	t.Parallel()
	const partition = 1
	w := startWorld(t, 2, fanouttest.Options{NotificationsAge: agedOutAge})
	sid := w.sessionIn(t, "ses_aged_out", partition)
	w.register(t, sid, ctxN(1))
	armA, a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitAll(t, armA, "replica A to run the router and both partitions")
	w.awaitMarker(t, sid, ctxN(1))
	s1 := w.directMail(t, sid)
	w.awaitCopies(t, "before the crash", sid, ctxN(1), s1)
	w.awaitCheckpoint(t, partition, s1)
	a.crash(t)
	checkpoint := w.checkpointOf(t, partition)
	testwait.Pause(3 * time.Second)
	s3 := w.directMail(t, sid)
	notifications := w.ops.Leader(bus.Stream)
	testwait.Until(t, "partition 1's copy fence to leave ENVOY_NOTIFICATIONS by age", func() (bool, bool) {
		_, err := notifications.LastBySubject(testnats.Context(t), bus.Stream, native.CopyFenceSubject(partition))
		return errors.Is(err, bus.ErrNoMessage), errors.Is(err, bus.ErrNoMessage)
	})

	type window struct {
		held bool
		err  error
	}
	left := make(chan window, 1)
	cfg := w.config("replica-b")
	var logs logtest.Recorder
	cfg.Logger = slog.New(&logs)
	var once sync.Once
	cfg.AfterOwnerKey = func(ctx context.Context, p uint32) error {
		if p == partition {
			once.Do(func() {
				held, err := awaitLeft(ctx, notifications, s3)
				left <- window{held, err}
			})
		}
		return nil
	}
	w.startArm(t, 1, cfg)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, record := range logs.Records() {
			var attrs []string
			record.Attrs(func(attr slog.Attr) bool { attrs = append(attrs, attr.String()); return true })
			t.Logf("replica B logged %s %q %v", record.Level, record.Message, attrs)
		}
	})
	got := testwait.Receive(t, "replica B's takeover of partition 1 to write the owner key and s3 to leave", left)
	if got.err != nil || !got.held {
		t.Fatalf("at replica B's owner-key write the stream held s3 at %d %t (%v); want it held then, to leave before the takeover reads the stream's first sequence", s3, got.held, got.err)
	}
	s4 := w.directMail(t, sid)
	testwait.WithinPolling(t, 60*time.Second, 100*time.Millisecond, "replica B to copy s4, or to stop an owner at a source that left by age", func() bool {
		return fanouttest.Logged(logs.Records(), store.ErrLeftByAge) != nil || slices.Equal(w.copiedSources(t, sid, ctxN(1)), []uint64{s1, s4})
	})
	if err := fanouttest.Logged(logs.Records(), store.ErrLeftByAge); err != nil {
		t.Fatalf("replica B stopped an owner at a source that left by age: %v", err)
	}
	mailbox := mailboxOf(t, sid, ctxN(1))
	fanouttest.RequireCopiedOrRetained(t, w.ops, w.messagesOn(t, native.MailboxStream, mailbox), mailbox, checkpoint, s3, s4)
}
