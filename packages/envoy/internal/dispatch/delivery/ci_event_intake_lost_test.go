package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

func failingCommits(r *ciRig) {
	outage := func() error { return errors.New("the injected outage") }
	r.tuning.beforeCommit.Store(&outage)
}

// An uncommitted message which expires produces one time-based gap, including
// when its batch repeatedly fails, it is handed back, or it is held.
func TestAMessageLeftUnworkedIsRecordedAsAGap(t *testing.T) {
	for _, mode := range []string{"commit", "handback", "held"} {
		t.Run(mode, func(t *testing.T) {
			calls := &heldCalls{}
			release := make(chan struct{})
			registry := recordingRegistry(&recordingCI{})
			if mode != "commit" {
				registry = holdingRegistry("unworked", calls, func(h cievents.HeldMessage) {
					if mode == "handback" {
						_ = h.NakWithDelay(time.Minute)
					} else {
						<-release
					}
				})
			}
			r := newCIRig(t, registry, ciRigOptions{maxAge: 2 * time.Second})
			if mode != "commit" {
				r.rowsTable()
			}
			r.start()
			if mode == "held" {
				t.Cleanup(func() { close(release) })
			}
			r.awaitBound()
			if mode == "commit" {
				failingCommits(r)
			}
			seq := r.publishDelivery(ciTestKind, "unworked", `{}`)
			stored, err := r.js.GetMsg(bus.Stream, seq)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "message fetched", func() (ciRigPosition, bool) {
				p, ok := r.position()
				return p, ok && p.fetched >= int64(seq) && p.behindSince != nil &&
					p.behindSince.Sub(stored.Time) < time.Millisecond && stored.Time.Sub(*p.behindSince) < time.Millisecond
			})
			gap := r.awaitGaps(1)[0]
			r.awaitFetches(3)
			if len(r.gapRows()) != 1 || r.gapCounter() != 1 || len(r.logged(ciGapsLost)) != 1 ||
				gap.from.Sub(stored.Time) >= time.Millisecond || stored.Time.Sub(gap.from) >= time.Millisecond {
				t.Errorf("gap %+v, rows %+v, count %d, logs %d; want one time-based gap", gap, r.gapRows(), r.gapCounter(), len(r.logged(ciGapsLost)))
			}
		})
	}
	t.Run("parked and caught up", func(t *testing.T) {
		r := newCIRig(t, cievents.NewRegistry(), ciRigOptions{maxAge: 2 * time.Second})
		r.start()
		r.awaitBound()
		seq := r.publishDelivery("check_suite", "parked", `{}`)
		r.awaitAckFloor(seq)
		if _, ok := r.parked(r.streamEpoch(), seq); !ok {
			t.Fatal("message not parked")
		}
		testwait.Span(t, 3*time.Second, "past MaxAge")
		r.awaitFetches(2)
		if gaps := r.gapRows(); len(gaps) != 0 {
			t.Errorf("parked message produced gaps %+v", gaps)
		}
	})
}

// Repeated checks extend one open row; a quiet check closes it before a
// later outage. Mutants count every extension or reuse the closed row.
func TestAQuietCheckSeparatesTwoTimeBasedGaps(t *testing.T) {
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: 2 * time.Second})
	r.start()
	r.awaitBound()
	failingCommits(r)
	r.publishDelivery(ciTestKind, "first-loss", `{}`)
	r.awaitGaps(1)
	r.awaitFetches(3)
	if r.gapCounter() != 1 {
		t.Fatalf("first gap count %d, want 1", r.gapCounter())
	}
	testwait.Until(t, "the first gap to close when caught up", func() (int, bool) {
		var closed int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_event_gaps where closed_at is not null`).Scan(&closed); err != nil {
			t.Fatal(err)
		}
		return closed, closed == 1
	})
	r.publishDelivery(ciTestKind, "second-loss", `{}`)
	r.awaitGaps(2)
	if r.gapCounter() != 2 {
		t.Errorf("two separate gaps counted %d, want 2", r.gapCounter())
	}
}

// A continuous stream of committed work does not become behind merely because
// the intake never becomes quiet. Mutant: advance behind_since only when quiet.
func TestConstantTrafficWithHoldsLongerThanMaxAgeRecordsNoGap(t *testing.T) {
	counts := &heldCalls{}
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_traffic", &recordingCI{},
		func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if !strings.HasPrefix(msg.ID, "held-") {
				return nil
			}
			msg.AfterCommit(func(h cievents.HeldMessage) {
				counts.started.Add(1)
				time.Sleep(time.Second)
				if err := h.Ack(); err != nil {
					t.Errorf("acknowledge held traffic: %v", err)
				}
			})
			return cievents.Held
		}))
	r := newCIRig(t, registry, ciRigOptions{maxAge: 2 * time.Second})
	r.start()
	r.awaitBound()
	end := time.Now().Add(6 * time.Second)
	var last uint64
	for i := 0; time.Now().Before(end); i++ {
		id := fmt.Sprintf("traffic-%d", i)
		if i%10 == 0 {
			id = fmt.Sprintf("held-%d", i)
		}
		last = r.publishDelivery(ciTestKind, id, `{}`)
		if i > 50 && i%10 == 0 && r.consumer().NumAckPending == 0 {
			t.Error("the durable became quiet during overlapping holds")
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.awaitAckFloor(last)
	if counts.started.Load() < 2 {
		t.Errorf("held work started %d times, want overlapping holds", counts.started.Load())
	}
	if gaps := r.gapRows(); len(gaps) != 0 {
		t.Errorf("continuous traffic produced gaps %+v", gaps)
	}
}

// Restart evaluates the stored time before advancing it. Mutant: update first.
func TestAStopLongerThanMaxAgeRecordsOneGap(t *testing.T) {
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: 2 * time.Second})
	_, stop := r.start()
	r.awaitBound()
	failingCommits(r)
	seq := r.publishDelivery(ciTestKind, "pending", `{}`)
	testwait.Until(t, "pending message fetched", func() (ciRigPosition, bool) {
		p, ok := r.position()
		return p, ok && p.fetched >= int64(seq) && p.behindSince != nil
	})
	stop()
	p, _ := r.position()
	testwait.Span(t, 3*time.Second, "pending message to expire")
	r.start()
	gap := r.awaitGaps(1)[0]
	if p.behindSince == nil || !gap.from.Equal(*p.behindSince) || r.gapCounter() != 1 {
		t.Errorf("gap %+v, stored %+v, count %d", gap, p, r.gapCounter())
	}
}

// Copies on a CI subject outside dispatch-ci's filters leave when their own reader acknowledges them.
// Mutant: comparing the stream first sequence to dispatch-ci's position.
func TestOtherSubjectsOfTheSharedStreamNeverReadAsAGap(t *testing.T) {
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{})
	_, stop := r.start()
	r.awaitBound()
	stop()
	if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: "other-ci", AckPolicy: natsgo.AckExplicitPolicy,
		FilterSubject: "notifications.github.*.*.ci.merge_group.>",
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := r.js.PullSubscribe("", "other-ci", natsgo.Bind(bus.Stream, "other-ci"))
	if err != nil {
		t.Fatal(err)
	}
	r.publishOutsideFilters(5)
	seq := r.publishDelivery(ciTestKind, "pending-ci", `{}`)
	msgs, err := sub.Fetch(5, natsgo.MaxWait(time.Second))
	if err != nil || len(msgs) != 5 {
		t.Fatalf("other CI reader fetched %d: %v", len(msgs), err)
	}
	for _, msg := range msgs {
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		if err := msg.AckSync(); err != nil {
			t.Fatal(err)
		}
		if _, err := r.js.GetMsg(bus.Stream, meta.Sequence.Stream); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("acknowledged CI message %d is retained: %v", meta.Sequence.Stream, err)
		}
	}
	kept := ciEnvelope("check_run", "kept-non-ci", `{}`)
	kept.Topic = "notifications.github.octo-org.octo-repo.pr.7.opened"
	keptSeq := r.publish(kept)
	if _, err := r.js.GetMsg(bus.Stream, keptSeq); err != nil {
		t.Fatalf("retention keeper did not retain a non-CI message: %v", err)
	}
	r.start()
	r.awaitAckFloor(seq)
	r.awaitFetches(2)
	if gaps := r.gapRows(); len(gaps) != 0 || r.gapCounter() != 0 {
		t.Errorf("non-CI removals produced gaps %+v", gaps)
	}
}

// Checks occur after fetch and bind, not while a commit blocks the fetch loop.
func TestTheGapCheckRunsAtBindAndAfterEachFetchNotOnATimer(t *testing.T) {
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
	r.start()
	r.awaitBound()
	release, reached := r.blockCommits(nil)
	t.Cleanup(release)
	r.publishDelivery(ciTestKind, "blocked", `{}`)
	testwait.Until(t, "blocked commit", func() (int64, bool) { return reached(), reached() > 0 })
	watched := r.watches.Load()
	testwait.Span(t, 2*time.Second, "expiration with no fetch")
	if gaps := r.gapRows(); len(gaps) != 0 || r.watches.Load() != watched {
		t.Fatalf("checks while blocked: %d; gaps %+v", r.watches.Load()-watched, gaps)
	}
	release()
	r.awaitGaps(1)
	t.Run("failed fetch rebind", recreatedWhileRunning)
}

// A lost durable is recreated at fetched_seq + 1, not at the end. A stand-in
// holds the copies while dispatch-ci is absent. Deletion here is fault injection.
func TestALostCIDurableIsCreatedAgainAtItsPositionAndRecordsAGap(t *testing.T) {
	for _, truncate := range []bool{false, true} {
		t.Run(fmt.Sprintf("first-sequence-advanced=%t", truncate), func(t *testing.T) {
			calls := &recordingCI{}
			r := newCIRig(t, recordingRegistry(calls), ciRigOptions{})
			r.standIn()
			_, stop := r.start()
			r.awaitBound()
			first := r.publishDelivery(ciTestKind, "already-applied", `{}`)
			r.awaitAckFloor(first)
			stop()
			for i := range 2 {
				r.publishDelivery(ciTestKind, fmt.Sprintf("before-loss-%d", i), `{}`)
			}
			if err := r.js.DeleteConsumer(bus.Stream, ciRigDurable); err != nil {
				t.Fatal(err)
			}
			var last uint64
			for i := range 3 {
				last = r.publishDelivery(ciTestKind, fmt.Sprintf("after-loss-%d", i), `{}`)
			}
			start, want := first+1, 6
			if truncate {
				r.purge(first + 2)
				start, want = first+2, 5
			}
			r.start()
			r.awaitAckFloor(last)
			info := r.consumer()
			if info.Config.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || info.Config.OptStartSeq != start {
				t.Errorf("recreated durable starts as %+v, want sequence %d", info.Config, start)
			}
			if calls.count() != want {
				t.Errorf("applied %d messages, want %d", calls.count(), want)
			}
			gap := r.awaitGaps(1)[0]
			if gap.firstSeq != first+1 || gap.lastSeq != first+1 || r.gapCounter() != 1 {
				t.Errorf("recreation gap %+v, count %d, want unknown size at %d", gap, r.gapCounter(), first+1)
			}
		})
	}
}

// The second process must bind the existing durable: recreating it at its
// floor drops this pending copy once the stand-in has acknowledged it.
func TestRollingRestartKeepsThePendingCopy(t *testing.T) {
	for _, mutant := range []bool{false, true} {
		t.Run(fmt.Sprintf("delete-and-recreate=%t", mutant), func(t *testing.T) {
			counts := &heldCalls{}
			release := make(chan struct{})
			r := newCIRig(t, holdingRegistry("pending", counts, func(h cievents.HeldMessage) {
				<-release
			}), ciRigOptions{ackWait: time.Second})
			r.rowsTable()
			r.standIn()
			_, stop := r.start()
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			r.awaitBound()
			seq := r.publishDelivery(ciTestKind, "pending", `{}`)
			sub, err := r.js.PullSubscribe("", "stand-in", natsgo.Bind(bus.Stream, "stand-in"))
			if err != nil {
				t.Fatal(err)
			}
			msgs, err := sub.Fetch(1, natsgo.MaxWait(time.Second))
			if err != nil || len(msgs) != 1 {
				t.Fatalf("stand-in fetched %d: %v", len(msgs), err)
			}
			if err := msgs[0].AckSync(); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "first holder starts", func() (int64, bool) { return counts.started.Load(), counts.started.Load() == 1 })
			floor := r.consumer().AckFloor.Stream
			close(release)
			stop()
			if mutant {
				// Fault injection: simulate the former take-over deleting and recreating the durable.
				if err := r.js.DeleteConsumer(bus.Stream, ciRigDurable); err != nil {
					t.Fatal(err)
				}
				if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
					Durable: ciRigDurable, AckPolicy: natsgo.AckExplicitPolicy,
					DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: floor + 1,
					FilterSubjects: ciDurableFilters, MaxDeliver: -1,
				}); err != nil {
					t.Fatal(err)
				}
			}
			r.startWith(holdingRegistry("pending", counts, func(h cievents.HeldMessage) {
				if err := h.Ack(); err != nil {
					t.Errorf("acknowledge after handover: %v", err)
				}
			}), r.metrics)
			if mutant {
				r.awaitGaps(1)
				r.awaitFetches(2)
				if counts.started.Load() != 1 || r.gapCounter() != 1 {
					t.Errorf("mutant holder starts %d, gaps %+v, count %d; want lost copy and one gap", counts.started.Load(), r.gapRows(), r.gapCounter())
				}
			} else {
				r.awaitAckFloor(seq)
				if counts.started.Load() != 2 || len(r.gapRows()) != 0 {
					t.Errorf("after handover holder starts %d, gaps %+v", counts.started.Load(), r.gapRows())
				}
			}
		})
	}
}
