package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldCalls struct {
	calls, started, acked atomic.Int64
}

func holdingRegistry(held string, counts *heldCalls, work func(cievents.HeldMessage)) *cievents.Registry {
	return cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_held", &recordingCI{}, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if msg.ID != held {
			return writeRow(ctx, tx, msg)
		}
		counts.calls.Add(1)
		msg.AfterCommit(func(h cievents.HeldMessage) {
			counts.started.Add(1)
			work(h)
			counts.acked.Add(1)
		})
		return cievents.Held
	}))
}

// In its row "with in-progress acknowledgements", its claim is that the server delivers no copy of
// a held message while the message's work acknowledges progress, so it asserts that the durable
// counts no redelivery. The window is the consumer's acknowledgement wait, 3 s. The work
// acknowledges progress once when it starts and then every 500 ms, for 5 s, so each report reaches
// the server far inside the window. With 0, 16 and 64 busy loops beside it on 4 processors, no copy
// came in 24 of 24 rows. With 80 busy loops, a copy came in 7 of 24.
func TestAHeldMessageIsNeitherAckedNorNakedAndItsCopyIsSkipped(t *testing.T) {
	t.Parallel()
	const ackWait, span, spans = 3 * time.Second, 500 * time.Millisecond, 10
	for _, row := range []struct {
		name       string
		progress   bool
		failCommit bool
	}{
		{name: "with in-progress acknowledgements", progress: true},
		{name: "without them", progress: false},
		{name: "a batch rolled back", progress: true, failCommit: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			counts := &heldCalls{}
			tick, release := make(chan struct{}), make(chan struct{})
			work := func(h cievents.HeldMessage) {
				if row.progress {
					_ = h.InProgress()
				}
				for {
					select {
					case <-tick:
						_ = h.InProgress()
					case <-release:
						_ = h.Ack()
						return
					}
				}
			}
			r := newCIRig(t, holdingRegistry("held-1", counts, work), ciRigOptions{ackWait: ackWait})
			free := sync.OnceFunc(func() { close(release) })
			r.rowsTable()
			if row.failCommit {
				var failed atomic.Bool
				failOnce := func() error {
					if failed.CompareAndSwap(false, true) {
						return errors.New("the injected commit failure")
					}
					return nil
				}
				r.tuning.beforeCommit.Store(&failOnce)
			}
			heldSeq := r.publishDelivery(ciTestKind, "held-1", `{}`)
			var last uint64
			for i := range 50 {
				last = r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
			}
			r.start()
			t.Cleanup(free)
			testwait.Until(t, "the 50 other messages to apply while the message is held", func() (int, bool) {
				return len(r.rows()), len(r.rows()) == 50
			})
			testwait.Until(t, "the held work to start", func() (int64, bool) { return counts.started.Load(), counts.started.Load() == 1 })
			if row.progress {
				for range spans {
					testwait.Span(t, span, "the held work's length past the ack wait is the fact under test: no state of the intake shows the work running, only its acknowledgement after it")
					tick <- struct{}{}
				}
			} else {
				testwait.Until(t, "a copy of the held message delivered again while it is held", func() (int, bool) {
					info := r.consumer()
					return info.NumRedelivered, info.NumRedelivered >= 1
				})
				fetched := r.fetches.Load()
				testwait.Until(t, "the intake to finish the fetch that took the copy", func() (int64, bool) {
					n := r.fetches.Load()
					return n, n > fetched
				})
			}
			info := r.consumer()
			if info.AckFloor.Stream >= heldSeq {
				t.Errorf("before its holder acknowledged it, the floor passed the held message: %d", info.AckFloor.Stream)
			}
			if row.progress && !row.failCommit && info.NumRedelivered != 0 {
				t.Errorf("while its work acknowledged progress for %s past a %s ack wait, the held message was delivered again (%d redelivered), want no copy",
					spans*span, ackWait, info.NumRedelivered)
			}
			free()
			r.awaitAckFloor(last)
			wantCalls := int64(1)
			if row.failCommit {
				wantCalls = 2
			}
			if counts.calls.Load() != wantCalls || counts.started.Load() != 1 {
				t.Errorf("the held message's handler ran %d times and its work started %d times, want %d and once",
					counts.calls.Load(), counts.started.Load(), wantCalls)
			}
		})
	}
}

func TestHeldMessagesNeverStopTheDurable(t *testing.T) {
	t.Parallel()
	releases := map[string]chan struct{}{}
	for i := 1; i <= 11; i++ {
		releases[fmt.Sprintf("hold-%d", i)] = make(chan struct{})
	}
	var mu sync.Mutex
	refused, started := map[string]int{}, map[string]bool{}
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_capped", &recordingCI{}, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		release, holds := releases[msg.ID]
		if !holds {
			return writeRow(ctx, tx, msg)
		}
		if !msg.CanHold() {
			mu.Lock()
			refused[msg.ID]++
			mu.Unlock()
			return fmt.Errorf("%w: past MaxHeld", cievents.RetryLater)
		}
		msg.AfterCommit(func(h cievents.HeldMessage) {
			mu.Lock()
			started[msg.ID] = true
			mu.Unlock()
			<-release
			_ = h.Ack()
		})
		return cievents.Held
	}))
	r := newCIRig(t, registry, ciRigOptions{maxAckPending: 20})
	r.rowsTable()
	r.tuning.maxHeld, r.tuning.retryLaterDelay = 10, 300*time.Millisecond
	for i := 1; i <= 11; i++ {
		r.publishDelivery(ciTestKind, fmt.Sprintf("hold-%d", i), `{}`)
	}
	r.start()
	t.Cleanup(func() {
		for _, release := range releases {
			select {
			case <-release:
			default:
				close(release)
			}
		}
	})
	testwait.Until(t, "ten messages held", func() (string, bool) {
		held := r.metricValue("envoy_dispatch_ci_intake_held_messages")
		return held, held == "10"
	})
	for i := range 30 {
		r.publishDelivery(ciTestKind, fmt.Sprintf("other-%d", i), `{}`)
	}
	testwait.Until(t, "the 30 other messages to apply while ten are held", func() (int, bool) { return len(r.rows()), len(r.rows()) == 30 })
	testwait.Until(t, "the eleventh hold request to be refused", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return refused["hold-11"], refused["hold-11"] >= 1
	})
	mu.Lock()
	eleventhHeld := started["hold-11"]
	mu.Unlock()
	if eleventhHeld || r.metricValue("envoy_dispatch_ci_intake_held_messages") != "10" {
		t.Fatalf("with ten held the eleventh was held (%t), held gauge %s; want it handed back and ten held",
			eleventhHeld, r.metricValue("envoy_dispatch_ci_intake_held_messages"))
	}
	close(releases["hold-1"])
	testwait.Until(t, "the eleventh to be held once one held message finished", func() (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		return started["hold-11"], started["hold-11"]
	})
	if !strings.Contains(r.metric("envoy_dispatch_ci_intake_held_messages"), "envoy_dispatch_ci_intake_held_messages 10") {
		t.Errorf("after the swap the held gauge reads %q, want 10", r.metric("envoy_dispatch_ci_intake_held_messages"))
	}
}

func TestTheStopWaitsForHeldWorkWithinItsBudget(t *testing.T) {
	t.Parallel()
	t.Run("work that ends within the budget", func(t *testing.T) {
		t.Parallel()
		counts := &heldCalls{}
		var r *ciRig
		r = newCIRig(t, holdingRegistry("held-1", counts, func(h cievents.HeldMessage) {
			testwait.Span(t, 500*time.Millisecond, "the held work's length is the fact under test: no state of the intake shows the work running, only its acknowledgement after it")
			if _, err := r.pool.Exec(context.Background(), `insert into ci_rig_rows (delivery, stream_epoch, stream_seq, published_at)
				values ('held-1', 0, $1, now())`, int64(h.StreamSeq)); err != nil {
				t.Errorf("the held work's write: %v", err)
			}
			_ = h.Ack()
		}), ciRigOptions{})
		r.rowsTable()
		r.publishDelivery(ciTestKind, "held-1", `{}`)
		_, stop := r.start()
		testwait.Until(t, "the held work to start", func() (int64, bool) { return counts.started.Load(), counts.started.Load() == 1 })
		stop()
		if rows := r.rows(); len(rows) != 1 || rows[0].delivery != "held-1" {
			t.Errorf("when the stop returned the held work had written %+v, want its one row", rows)
		}
	})
	t.Run("work that outlives the budget", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		counts := &heldCalls{}
		r := newCIRig(t, holdingRegistry("held-1", counts, func(h cievents.HeldMessage) {
			<-release
			_ = h.Ack()
		}), ciRigOptions{})
		r.tuning.stopBudget = 300 * time.Millisecond
		r.publishDelivery(ciTestKind, "held-1", `{}`)
		_, stop := r.start()
		testwait.Until(t, "the held work to start", func() (int64, bool) { return counts.started.Load(), counts.started.Load() == 1 })
		began := time.Now()
		stop()
		if took := time.Since(began); took < 300*time.Millisecond || took > 5*time.Second {
			t.Errorf("the stop with work past its budget took %s, want its 300 ms budget and little more", took)
		}
		if len(r.logged(ciHeldWorkOutlived)) != 1 {
			t.Errorf("the stop logged %d WARN lines for the work it left running, want 1", len(r.logged(ciHeldWorkOutlived)))
		}
	})
}

func TestAHeldMessageHandedBackIsWorkedAgain(t *testing.T) {
	t.Parallel()
	var applies, works atomic.Int64
	var r *ciRig
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_handed_back", &recordingCI{},
		func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			applies.Add(1)
			msg.AfterCommit(func(h cievents.HeldMessage) {
				if works.Add(1) == 1 {
					if err := h.NakWithDelay(time.Second); err != nil {
						t.Errorf("hand the held message back: %v", err)
					}
					return
				}
				if _, err := r.pool.Exec(context.Background(), `insert into ci_rig_rows (delivery, stream_epoch, stream_seq, published_at)
					values ('completed', 0, $1, now())`, int64(h.StreamSeq)); err != nil {
					t.Errorf("complete the work: %v", err)
				}
				_ = h.Ack()
			})
			return cievents.Held
		}))
	r = newCIRig(t, registry, ciRigOptions{})
	r.rowsTable()
	seq := r.publishDelivery(ciTestKind, "handed-back", `{}`)
	r.start()
	r.awaitAckFloor(seq)
	var claims int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from applied_deliveries
		where delivery_id = 'handed-back' and effect = 'ci_rig_handed_back'`).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	rows := r.rows()
	if applies.Load() != 2 || works.Load() != 2 || len(rows) != 1 || rows[0].delivery != "completed" || claims != 1 {
		t.Errorf("the handed-back message was applied %d times, its work ran %d times, it left rows %+v and %d claims; "+
			"want applied and worked twice, one completed row and one claim", applies.Load(), works.Load(), rows, claims)
	}
}

func TestAHeldClaimStaysPendingUntilItsAck(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var starts, completions atomic.Int64
	var r *ciRig
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_cut_off", &recordingCI{},
		func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			msg.AfterCommit(func(h cievents.HeldMessage) {
				if starts.Add(1) == 1 {
					<-release
					return
				}
				if _, err := r.pool.Exec(context.Background(), `insert into ci_rig_rows (delivery, stream_epoch, stream_seq, published_at)
					values ('completed', 0, $1, now())`, int64(h.StreamSeq)); err != nil {
					t.Errorf("complete the work: %v", err)
				}
				if err := h.Ack(); err != nil {
					t.Errorf("acknowledge the completed work: %v", err)
					return
				}
				completions.Add(1)
			})
			return cievents.Held
		}))
	r = newCIRig(t, registry, ciRigOptions{ackWait: 2 * time.Second, duplicates: time.Second})
	r.rowsTable()
	r.tuning.stopBudget = 200 * time.Millisecond
	seq := r.publishDelivery(ciTestKind, "cut-off", `{}`)
	_, stop := r.start()
	testwait.Until(t, "the first work to start", func() (int64, bool) { return starts.Load(), starts.Load() == 1 })
	stop()
	if len(r.logged(ciHeldWorkOutlived)) != 1 {
		t.Fatalf("the stop logged %d WARN lines for the work it left running, want 1", len(r.logged(ciHeldWorkOutlived)))
	}
	r.start()
	r.awaitAckFloor(seq)
	var pending int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from ci_event_held`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 2 || completions.Load() != 1 || len(r.rows()) != 1 || pending != 0 || r.refusedDuplicates() != 0 {
		t.Errorf("the work started %d times and completed %d times, with %d completion rows, %d pending claims and %d duplicates; "+
			"want started twice, completed once, one row, none pending and no duplicate", starts.Load(), completions.Load(),
			len(r.rows()), pending, r.refusedDuplicates())
	}
	copied := r.republish(ciEnvelope(ciTestKind, "cut-off", `{}`))
	r.awaitAckFloor(copied)
	if starts.Load() != 2 || r.refusedDuplicates() != 1 {
		t.Errorf("after the Ack a copy started the work (%d starts in all) and was refused %d times as a duplicate; want no start and one",
			starts.Load(), r.refusedDuplicates())
	}
}

func (r *ciRig) refusedDuplicates() int {
	total := 0
	for _, line := range strings.Split(r.metric("envoy_dispatch_ci_intake_refused_total"), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && strings.Contains(fields[0], `reason="duplicate"`) {
			n, _ := strconv.Atoi(fields[1])
			total += n
		}
	}
	return total
}
