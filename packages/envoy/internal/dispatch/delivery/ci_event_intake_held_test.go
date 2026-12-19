package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Held messages (D6, "A held message"): a handler that holds a message writes its claim in the
// batch, registers its work with AfterCommit and answers Held; the loop starts the work once the
// batch commits, neither acknowledges nor hands the message back, skips a redelivered copy while it
// is held, and caps the held messages at MaxHeld.

// heldCalls counts, of one delivery, the handler's calls and the starts of the work it registered.
type heldCalls struct {
	calls, started, acked atomic.Int64
}

// holdingRegistry is a registry whose handler of ciTestKind holds the delivery named held with work,
// counting on counts, and stores every other message in ci_rig_rows.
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

// A held message, held for 5 s against an ack wait of 2 s, is neither acknowledged nor handed back
// by the loop: (a) with in-progress acknowledgements every 0.5 s its handler runs once, the
// acknowledgement floor passes it only after its holder's acknowledgement, and 50 other messages
// apply meanwhile; (b) without them, the copy the server delivers again after 2 s is skipped while
// held, so the handler runs once; (c) a batch rolled back by an injected commit error never starts
// the work, and the message is applied and held once on its redelivery. Mutants: the loop
// acknowledges a held message (the floor passes it before 5 s; fails); the loop hands a held copy to
// the handler (two calls; fails).
func TestAHeldMessageIsNeitherAckedNorNakedAndItsCopyIsSkipped(t *testing.T) {
	t.Parallel()
	holdFor := func(progress bool) func(cievents.HeldMessage) {
		return func(h cievents.HeldMessage) {
			for range 10 {
				time.Sleep(500 * time.Millisecond)
				if progress {
					_ = h.InProgress()
				}
			}
			_ = h.Ack()
		}
	}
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
			r := newCIRig(t, holdingRegistry("held-1", counts, holdFor(row.progress)), ciRigOptions{ackWait: 2 * time.Second})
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
			began := time.Now()
			r.start()
			testwait.Until(t, "the 50 other messages to apply while the message is held", func() (int, bool) {
				return len(r.rows()), len(r.rows()) == 50
			})
			if counts.acked.Load() == 0 {
				if info := r.consumer(); info.AckFloor.Stream >= heldSeq {
					t.Errorf("before its holder acknowledged it, the floor passed the held message: %d", info.AckFloor.Stream)
				}
			}
			r.awaitAckFloor(last)
			if took := time.Since(began); took < 5*time.Second {
				t.Errorf("the floor passed the held message after %s, before its holder's 5 s", took)
			}
			if counts.calls.Load() != 1 || counts.started.Load() != 1 {
				t.Errorf("the held message's handler ran %d times and its work started %d times, want once each", counts.calls.Load(), counts.started.Load())
			}
			if !row.progress {
				if info := r.consumer(); info.NumRedelivered == 0 {
					t.Errorf("the server delivered no copy of the held message, so the row shows no skip")
				}
			}
		})
	}
}

// With MaxAckPending 20 and MaxHeld 10, ten held messages leave the durable delivering: 30 messages of
// other kinds apply while they are held; an eleventh hold request finds CanHold false, is handed back
// with the delay, and is held once one held message finishes. Mutant: no cap (the eleventh is held
// beside the ten; fails).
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
	t.Cleanup(func() {
		for _, release := range releases {
			select {
			case <-release:
			default:
				close(release)
			}
		}
	})
	for i := 1; i <= 10; i++ {
		r.publishDelivery(ciTestKind, fmt.Sprintf("hold-%d", i), `{}`)
	}
	r.start()
	testwait.Until(t, "ten messages held", func() (string, bool) {
		held := r.metricValue("envoy_dispatch_ci_intake_held_messages")
		return held, held == "10"
	})
	r.publishDelivery(ciTestKind, "hold-11", `{}`)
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
