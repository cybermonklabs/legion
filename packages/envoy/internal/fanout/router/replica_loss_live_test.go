//go:build natslive

package router_test

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/logtest"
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
// 15 s of the renewal. With the mailbox fence's delete losing one answer too, its partition takeover
// stops at that second lost answer, reporting NATS unavailable (store.ErrUnavailable), before any
// copy: a takeover that sent the delete again would install the mailbox fence and copy, and report
// nothing. The deletes are then answered again, and its next round takes the partition over,
// installing both fences, and copies the message and one stored after the report, each once. With
// reads every five seconds and one answer lost, the copy lands past the 15 s.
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
		want                  int
	}{
		{name: "reads each second, one answer lost", lostCopy: 1, want: resumes},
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
			copyFence := fanouttest.LastOn(t, w.leader, bus.Stream, native.CopyFenceSubject(0))
			mailboxFence := fanouttest.LastOn(t, w.leader, native.MailboxStream, native.MailboxFenceSubject(0))

			renewed := fanouttest.AwaitRenewal(t, w.operator, 0)
			a.crash(t)
			src := w.directMail(t, sid)
			testwait.Pause(time.Until(renewed.Add(fanouttest.SurvivorStart)))

			cfg := w.config("replica-b", unbounded)
			cfg.ContendEvery = row.contendEvery
			var logs logtest.Recorder
			cfg.Logger = slog.New(&logs)
			_, b := w.startArm(t, 1, cfg)
			lostCopy := fanouttest.LoseDeleteAnswers(b.proxy, bus.Stream, copyFence.Sequence, row.lostCopy)
			lostMailbox := fanouttest.LoseDeleteAnswers(b.proxy, native.MailboxStream, mailboxFence.Sequence, row.lostMailbox)

			switch row.want {
			case unavailable:
				reported := testwait.Until(t, "replica B's partition takeover to report NATS unavailable", func() (error, bool) {
					err := fanouttest.Unavailable(logs.Records())
					return err, err != nil
				})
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
			}
		})
	}
}
