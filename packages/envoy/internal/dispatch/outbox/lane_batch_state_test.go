package outbox

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type laneStateBatch struct {
	items  []bus.BatchItem
	answer chan bus.BatchOutcome
}

type laneStateSender struct {
	publishOnly
	batches chan laneStateBatch
	plain   []contracts.Envelope
}

func (s *laneStateSender) PublishBatchAsync(_ context.Context, items []bus.BatchItem) bus.BatchSends {
	answer := make(chan bus.BatchOutcome, 1)
	s.batches <- laneStateBatch{items: slices.Clone(items), answer: answer}
	return bustest.FanOutBatch(len(items), answer)
}

func (s *laneStateSender) PublishAsync(item contracts.Envelope) <-chan error {
	s.plain = append(s.plain, item)
	return answered(nil)
}

func laneStateChain(owner string) *chain {
	c := &chain{owner: owner}
	for index := range 3 {
		subject := "notifications.dispatch.issue." + owner + ".message.created"
		event := &batchEvent{
			pendingEvent: pendingEvent{owner: owner, due: true, event: model.Event{ID: int64(index + 1)}},
			item: contracts.Envelope{
				EventID: fmt.Sprintf("%s-%d", owner, index), SourceEventID: fmt.Sprint(index + 1),
				DedupeKey: fmt.Sprintf("%s-%d", owner, index), Topic: subject, Payload: `{}`,
			},
		}
		send := &chainSend{event: event, dest: destination{subject: subject}}
		event.sends = []*chainSend{send}
		c.sends = append(c.sends, send)
	}
	return c
}

func TestAStoppedPassDrainsItsLaneBatchBeforeReturning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sender := &laneStateSender{batches: make(chan laneStateBatch, 1)}
		c := laneStateChain("T-1")
		done := make(chan struct{})
		go func() {
			sendChains(ctx, Deps{LaneWindow: 200}, unfenced{}, uuid.Nil, sender, []*chain{c}, func(string) {})
			close(done)
		}()
		synctest.Wait()
		var batch laneStateBatch
		select {
		case batch = <-sender.batches:
		default:
			t.Fatal("the pass never opened the lane's batch")
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the pass returned while its lane batch could still send")
		default:
		}
		batch.answer <- bus.BatchOutcome{Sent: 3, Err: context.Canceled}
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("the pass did not return after draining the lane outcome")
		}
		if len(sender.plain) != 0 {
			t.Fatalf("the cancelled pass replayed %d sends", len(sender.plain))
		}
	})
}

type stoppingContext struct {
	context.Context
	stopped atomic.Bool
}

func (c *stoppingContext) Err() error {
	if c.stopped.Load() {
		return context.Canceled
	}
	return nil
}

func TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives(t *testing.T) {
	for _, row := range []struct {
		name  string
		start func() (context.Context, func(answer func()))
	}{
		{"the answer is in before the pass reads the stop", answeredBeforeTheStopIsRead},
		{"the answer comes after the pass woke to the stop", answeredAfterThePassWokeToTheStop},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := row.start()
				sender := &laneStateSender{batches: make(chan laneStateBatch, 1)}
				c := laneStateChain("T-1")
				done := make(chan struct{})
				go func() {
					sendChains(ctx, Deps{LaneWindow: 200}, unfenced{}, uuid.Nil, sender, []*chain{c}, func(string) {})
					close(done)
				}()
				synctest.Wait()
				var batch laneStateBatch
				select {
				case batch = <-sender.batches:
				default:
					t.Fatal("the pass never opened the lane's batch")
				}
				stop(func() { batch.answer <- bus.BatchOutcome{Sent: 3, Stored: 2, Err: context.Canceled} })
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("the pass did not return after its lane batch answered")
				}
				for index, send := range c.sends {
					want := reached
					if index == 2 {
						want = lost
					}
					if send.state != want {
						t.Errorf("send %d settled in state %d, want %d: the stream stored the first two of the batch", index, send.state, want)
					}
				}
				if len(sender.plain) != 0 || len(sender.batches) != 0 {
					t.Errorf("the stopped pass sent %d more publishes and %d more batches, want none", len(sender.plain), len(sender.batches))
				}
			})
		})
	}
}

func answeredBeforeTheStopIsRead() (context.Context, func(answer func())) {
	ctx := &stoppingContext{Context: context.Background()}
	return ctx, func(answer func()) {
		ctx.stopped.Store(true)
		answer()
	}
}

func answeredAfterThePassWokeToTheStop() (context.Context, func(answer func())) {
	ctx, cancel := context.WithCancel(context.Background())
	return ctx, func(answer func()) {
		cancel()
		synctest.Wait()
		answer()
	}
}

func TestALaneBatchSettlesItsOwnerWithoutWaitingForAnotherOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &laneStateSender{batches: make(chan laneStateBatch, 2)}
		finished := make(chan string, 2)
		done := make(chan struct{})
		go func() {
			sendChains(context.Background(), Deps{}, unfenced{}, uuid.Nil, sender,
				[]*chain{laneStateChain("T-1"), laneStateChain("T-2")}, func(owner string) { finished <- owner })
			close(done)
		}()
		synctest.Wait()
		if len(sender.batches) != 2 {
			t.Fatalf("the pass opened %d batches, want one for each owner", len(sender.batches))
		}
		first, second := <-sender.batches, <-sender.batches
		second.answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
		synctest.Wait()
		select {
		case owner := <-finished:
			if owner != "T-2" {
				t.Fatalf("settled %s before its answers, want only T-2", owner)
			}
		default:
			t.Fatal("T-2's answered batch waited for T-1's unacknowledged batch")
		}
		select {
		case owner := <-finished:
			t.Fatalf("also settled %s while T-1 still had no answer", owner)
		default:
		}
		first.answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
		synctest.Wait()
		if owner := <-finished; owner != "T-1" {
			t.Fatalf("the remaining settled owner is %s, want T-1", owner)
		}
		select {
		case <-done:
		default:
			t.Fatal("the pass did not return after both owners settled")
		}
	})
}
