package outbox

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnIntentPastItsBoundGivesUpAndTheLaterOnesGoOn: an intent the relay never tried keeps the
// duplicate window's bound, 72 hours from the earlier of its commit and its attempt's creation
// (model.DeliveryIntent.Bound, INFRA-187 v92), and an intent past it settles failed and holds
// nothing back (dispatch://INFRA-7343, R2's Design; the architect's decision,
// dispatch://INFRA-7343/comment/530b8023-68f1-43a3-9542-0c21ceb66558). An attempt-1 intent whose
// event the outbox does not publish is its event's batch's to send, so the intent pass never
// reads it, and every later intent of its lane waits behind it (earlierUnreadIntentSQL): without
// the bound, an event the outbox can never publish would hold them for good.
//
// Two direct messages to s-past-day, and one to s-day-tick, are written before the outbox runs.
// The first message's event is held unpublished (backed off an hour) and the second's is recorded
// published, as a batch that started later but ended sooner leaves them. s-day-tick's sends are
// answered with an outage, so every pass ends by arming its back-off timer, which is how the test
// reads that a pass has ended. After a full pass, the listener has taken no send under either
// message's key. Then the first intent's commit and its attempt's creation are put 72 hours back,
// which is how the database's clock moved that far ahead reads them, and the pass is woken: the
// first intent and its attempt settle failed, saying its event was not published, with the
// attempt's failed receipt and nothing sent under its key, and the second message is then sent,
// once, and settles sent.
func TestAnIntentPastItsBoundGivesUpAndTheLaterOnesGoOn(t *testing.T) {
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
				"and its intent was inside its bound, want none", sends, index+1, first)
		}
		if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending {
			t.Fatalf("message %d's intent reads %+v inside the first intent's bound, want it pending", index+1, held)
		}
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		with intent as (
			update delivery_intents set created_at = created_at - interval '72 hours' where id = $1
			returning post_id, target, attempt
		)
		update comment_deliveries d set created_at = d.created_at - interval '72 hours'
		from intent where d.comment_id = intent.post_id and d.target = intent.target and d.attempt = intent.attempt
	`, intents[0].ID); err != nil {
		t.Fatalf("move the first intent's commit and its attempt's creation 72 hours back: %v", err)
	}
	outbox.signalIntents()
	given := awaitIntentSettled(t, rig.database, intents[0].ID)
	if given.State != model.IntentFailed || given.LastError == nil || !strings.Contains(*given.LastError, "its event was not published") {
		t.Fatalf("the first intent past its bound reads %+v (last error %v), want failed, saying its event was not published",
			given, given.LastError)
	}
	if attempt := messageAttempt(t, rig.database, messages[0], 1); attempt.state != model.DeliveryStateFailed ||
		attempt.failure == nil || *attempt.failure != *given.LastError {
		t.Fatalf("the first message's attempt reads %s with error %v, want failed with the intent's reason %q",
			attempt.state, attempt.failure, *given.LastError)
	}
	var receipts int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from events
		where type = 'message.delivery' and payload->>'message_id' = $1 and payload->>'attempt' = '1'
		  and payload->>'state' = $2
	`, messages[0], model.DeliveryStateFailed).Scan(&receipts); err != nil {
		t.Fatalf("count the first message's failed receipts: %v", err)
	}
	if receipts != 1 {
		t.Fatalf("the log holds %d failed message.delivery receipts of the first message's attempt, want 1", receipts)
	}

	later := awaitIntentSettled(t, rig.database, intents[1].ID)
	if later.State != model.IntentSent {
		t.Fatalf("the second message's intent settled as %+v once the first gave up, want sent", later)
	}
	if sends := listener.sendsUnder(intents[0].DedupeID); len(sends) > 0 {
		t.Fatalf("the listener took %v under the first message's key, want nothing: an intent past its bound settles with no send", sends)
	}
	if sends := listener.sendsUnder(intents[1].DedupeID); len(sends) != 1 {
		t.Fatalf("the listener took %v under the second message's key, want one send", sends)
	}
	if publishedAt(t, rig.database, first) != nil {
		t.Fatalf("the first message's event %d was published while the test held it back", first)
	}
}
