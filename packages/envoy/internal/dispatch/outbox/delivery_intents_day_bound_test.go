package outbox

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An untried deliberate intent remains pending while its event is unpublished, even after
// the former commit-age boundary. Publishing its event releases both same-recipient sends.
func TestAnUnpublishedDeliberateIntentOutlivesItsDay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session, ticker = "s-past-day", "s-day-tick"
	listener := newStandInListener(t, map[string]string{session: answersStored, ticker: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	tick := rig.directMessage(t, ticker, "s-day-tick, a message whose sends back off.")
	messages := make([]string, 2)
	intents := make([]model.DeliveryIntent, len(messages))
	for index := range intents {
		messages[index] = rig.directMessage(t, session, fmt.Sprintf("s-past-day, direct message %d.", index+1))
		intents[index] = requireCommittedIntents(t, rig.database, messages[index], 1)[0]
	}
	tickIntent := requireCommittedIntents(t, rig.database, tick, 1)[0]
	first := eventOfPost(t, rig.database, "message.created", messages[0])
	second := eventOfPost(t, rig.database, "message.created", messages[1])
	if _, err := rig.database.Pool.Exec(ctx, `
		update events set next_attempt_at = now() + interval '1 hour' where id = $1
	`, first); err != nil {
		t.Fatalf("hold the first message's event %d unpublished: %v", first, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update events set published_at = now() where id = $1
	`, second); err != nil {
		t.Fatalf("record the second message's event %d published: %v", second, err)
	}

	timers := clocktest.New(time.Time{})
	var arms atomic.Int64
	outbox := New(rig.deps(t))
	outbox.clock = timers
	outbox.afterIntentPassArmed = func(time.Duration) { arms.Add(1) }
	t.Cleanup(runOn(t, outbox))

	awaitFailedTry(t, rig.database, tickIntent.ID, 1)
	waitFor(t, "the pass that backed s-day-tick's intent off to end", func() bool { return arms.Load() > 0 })
	passes := arms.Load()
	outbox.signalIntents()
	waitFor(t, "the pass the wake ran to end", func() bool { return arms.Load() > passes })
	for index, intent := range intents {
		if sends := listener.sendsUnder(intent.DedupeID); len(sends) > 0 {
			t.Fatalf("the listener took %v under message %d's key while the first message's event %d was not yet published "+
				"and its intent was inside its day, want none", sends, index+1, first)
		}
		if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending {
			t.Fatalf("message %d's intent reads %+v inside the first intent's day, want it pending", index+1, held)
		}
	}

	ageIntent(t, rig.database, intents[0].ID)
	passes = arms.Load()
	outbox.signalIntents()
	waitFor(t, "the age-boundary pass to end while the earlier event is unpublished", func() bool {
		return arms.Load() > passes
	})
	for _, intent := range intents {
		held := intentByID(t, rig.database, intent.ID)
		if held.State != model.IntentPending || held.FirstTriedAt != nil || len(listener.sendsUnder(intent.DedupeID)) != 0 {
			t.Fatalf("intent %s became %s with first try %v and sends %v while its earlier event was unpublished; want pending and untried",
				intent.ID, held.State, held.FirstTriedAt, listener.sendsUnder(intent.DedupeID))
		}
	}
	var receipts int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from events
		where type = 'message.delivery' and payload->>'message_id' = $1 and payload->>'attempt' = '1'
		  and payload->>'state' = $2
	`, messages[0], model.DeliveryStateFailed).Scan(&receipts); err != nil {
		t.Fatalf("count the first message's failed receipts: %v", err)
	}
	if receipts != 0 {
		t.Fatalf("the log holds %d failed receipts for the pending first send, want none", receipts)
	}
	if publishedAt(t, rig.database, first) != nil {
		t.Fatalf("the first message's event %d was published while the test held it back", first)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update events set next_attempt_at = now() where id = $1
	`, first); err != nil {
		t.Fatalf("release the first message's event %d: %v", first, err)
	}
	outbox.signal()
	awaitFiring(t, timers, "both deliberate sends to settle after publication", func() bool {
		for _, intent := range intents {
			if intentByID(t, rig.database, intent.ID).State == model.IntentPending {
				return false
			}
		}
		return true
	})
	rig.requireSentInOrder(t, session, intents)
}

func TestUntriedDeliberateIntentOutlivesBatchWaits(t *testing.T) {
	t.Parallel()
	for _, wait := range []string{"batch_topic_order", "reserved_owner"} {
		t.Run(wait, func(t *testing.T) {
			ctx := testwait.Context(t)
			const session = "s-awaiting-batch"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			earlier := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(relayIssue), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "other"},
				Payload: model.Message{ID: uuid.NewString(), IssueKey: new(relayIssue), Body: "Earlier issue event"},
			})
			write := func() model.DeliveryIntent {
				post := rig.mention(t, "A deliberate mention in the same issue.", nil, "session:"+session)
				return requireCommittedIntents(t, rig.database, post, 1)[0]
			}
			var intent model.DeliveryIntent
			if wait == "batch_topic_order" {
				intent = write()
			}

			holds := make(chan struct{})
			reached := make(chan struct{}, 1)
			release := sync.OnceFunc(func() { close(holds) })
			rig.published.setRefuse(func(item contracts.Envelope) error {
				if item.EventID == envelopeKey(earlier.ID) &&
					item.Topic == "notifications.dispatch.issue.T-1.message.created" {
					select {
					case reached <- struct{}{}:
					default:
					}
					select {
					case <-holds:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			})
			deps := rig.deps(t)
			deps.lanes = newLanes(func() {})
			box := holding(t, deps)
			var firstScan batchResult
			var firstErr error
			done := make(chan struct{})
			go func() {
				firstScan, firstErr = scanBatch(ctx, deps, unfenced{}, box.instance)
				close(done)
			}()
			t.Cleanup(func() {
				release()
				<-done
			})
			testwait.Receive(t, "earlier issue topic send held before its answer", reached)

			if wait == "reserved_owner" {
				intent = write()
				secondScan, err := scanBatch(ctx, deps, unfenced{}, box.instance)
				if err != nil || !secondScan.excluded || secondScan.sendable != 0 {
					t.Fatalf("UNKNOWN: the scan beside the held owner returned excluded=%t sendable=%d err=%v",
						secondScan.excluded, secondScan.sendable, err)
				}
			}
			if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 0 {
				t.Fatalf("UNKNOWN: the later intent reached its listener before the held topic was answered: %v", sends)
			}
			ageIntent(t, rig.database, intent.ID)
			if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
				t.Fatalf("UNKNOWN: the pass at the expiry boundary failed=%t fenced=%t", failed, fenced)
			}
			afterPass := intentByID(t, rig.database, intent.ID)
			if afterPass.State != model.IntentPending || afterPass.FirstTriedAt != nil ||
				len(listener.sendsUnder(intent.DedupeID)) != 0 {
				t.Errorf("the intent at the former bound is %s, first try %v, sends %v; want pending and untried",
					afterPass.State, afterPass.FirstTriedAt, listener.sendsUnder(intent.DedupeID))
			}
			releasedAt := time.Now()
			release()
			testwait.Receive(t, "the first batch to return after releasing the held topic", done)
			if firstErr != nil {
				t.Fatalf("the first batch returned %v", firstErr)
			}
			if wait == "batch_topic_order" && firstScan.sendable < 2 {
				t.Errorf("UNKNOWN: first batch read %d sendable events; want both earlier and deliberate events", firstScan.sendable)
			}
			if end := box.scan(ctx, unfenced{}); end.failed || end.fenced || end.natsLost {
				t.Fatalf("the scan after the held owner returned ended %+v", end)
			}
			if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
				t.Fatalf("the intent pass after publication failed=%t fenced=%t", failed, fenced)
			}
			sends := listener.sendsUnder(intent.DedupeID)
			final := intentByID(t, rig.database, intent.ID)
			if len(sends) != 1 || sends[0].answered != sendStored || final.State != model.IntentSent {
				t.Fatalf("after the block cleared, intent %s became %s with sends %v; want one stored first send",
					intent.ID, final.State, sends)
			}
			t.Logf("released the held topic, then observed the deliberate intent settled in %s", time.Since(releasedAt))
		})
	}
}
