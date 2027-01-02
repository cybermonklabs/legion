package outbox

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnUntriedIntentPastItsBoundGivesUpAndTheLaterOnesGoOn: the relay's bound on an intent no
// relay tried is its window bound, model.IntentSendWindow (the stream's 72-hour duplicate window)
// from the earlier of its commit and its attempt's creation, and an intent past it settles failed
// and holds nothing back.
// An attempt-1 intent whose event the outbox does not publish is its event's batch's to send, so
// the intent pass never reads it, and every later intent of its lane waits behind it
// (earlierUnreadIntentSQL): without the bound, an event the outbox can never publish would hold
// them for good.
//
// Two direct messages to s-past-day, and one to s-day-tick, are written before the outbox runs.
// The first message's event is held unpublished (backed off an hour) and the second's is recorded
// published, as a batch that started later but ended sooner leaves them. s-day-tick's sends are
// answered with an outage, so every pass ends by arming its back-off timer, which is how the test
// reads that a pass has ended. After a full pass, the listener has taken no send under either
// message's key. Then the first intent's commit is put the bound back, which is how the
// database's clock moved that far ahead reads it, and the pass is woken: the first intent and its
// attempt settle failed, saying its event was not published, with the attempt's failed receipt
// and nothing sent under its key, and the second message is then sent, once, and settles sent.
func TestAnUntriedIntentPastItsBoundGivesUpAndTheLaterOnesGoOn(t *testing.T) {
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
	first := eventOfPost(t, rig.database, "comment.created", messages[0])
	second := eventOfPost(t, rig.database, "comment.created", messages[1])
	if _, err := rig.database.Pool.Exec(ctx, `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
	`, first); err != nil {
		t.Fatalf("hold the first message's event %d unpublished: %v", first, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update event_delivery_state set published_at = now() where id = $1
	`, second); err != nil {
		t.Fatalf("record the second message's event %d published: %v", second, err)
	}

	timers := clocktest.New(time.Time{})
	var arms atomic.Int64
	outbox := New(rig.deps(t))
	outbox.clock = timers
	setAfterIntentPassArmed(t, outbox, func(time.Duration) { arms.Add(1) })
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

	ageIntent(t, rig.database, intents[0].ID, model.IntentSendWindow)
	outbox.signalIntents()
	given := awaitIntentSettled(t, rig.database, intents[0].ID)
	if given.State != model.IntentFailed || given.LastError == nil || !strings.Contains(*given.LastError, "its event was not published") {
		t.Fatalf("the first intent past its bound reads %+v (last error %v), want failed, saying its event was not published",
			given, given.LastError)
	}
	if attempt := commentAttempt(t, rig.database, messages[0], "session:"+session, 1); attempt.state != model.DeliveryStateFailed ||
		attempt.failure == nil || *attempt.failure != *given.LastError {
		t.Fatalf("the first message's attempt reads %s with error %v, want failed with the intent's reason %q",
			attempt.state, attempt.failure, *given.LastError)
	}
	if receipts := commentReceiptsIn(t, rig.database, messages[0], "session:"+session, 1, model.DeliveryStateFailed); receipts != 1 {
		t.Fatalf("the log holds %d failed comment.delivery receipts of the first message's attempt, want 1", receipts)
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

// A relay can end with its post still waiting and no time recorded for the next try, and then nobody tells the intent pass
// of that post. The outbox here never gets a LISTEN connection, nothing is written after the post, and the outbox's clock
// moves once, by the wait that the pass chose.
func TestAPostThatItsRelayLeavesWaitingGoesOnWithNobodyToWakeThePass(t *testing.T) {
	t.Parallel()
	const session = "s-quiet-hour"
	for _, row := range []struct {
		name        string
		age         time.Duration
		reads, then time.Duration
		inTheTry    bool
		state       string
		sends       int
	}{
		{
			name:  "its first day ends during its first try",
			reads: model.IntentMaxRetryAge - time.Minute, then: model.IntentMaxRetryAge + time.Minute, inTheTry: true,
			state: model.IntentSent, sends: 1,
		},
		{
			name: "the pass reads its bound as passed before the relay does",
			age:  model.IntentSendWindow + time.Hour, reads: -2 * time.Hour,
			state: model.IntentFailed,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relayClock, stamp := clocktest.New(time.Now()), storetest.NewStatementGate()
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener, func(input *api.DepsInput) {
				input.Clock, input.Store = relayClock, tracedStore(t, input.Store, stamp)
			})
			post := rig.mention(t, "s-quiet-hour, a word.", nil, "session:"+session)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			ageIntent(t, rig.database, intent.ID, row.age)
			goesOn := func() { relayClock.Set(intent.CreatedAt.Add(row.then)) }
			relayClock.Set(intent.CreatedAt.Add(row.reads))
			if row.inTheTry {
				stamp.Arm(func(data pgx.TraceQueryStartData) bool {
					return strings.Contains(data.SQL, "set send_first_tried_at = coalesce(")
				}, func(context.Context, *pgx.Conn) { goesOn() })
			}

			deps := rig.deps(t)
			deps.Publisher = nil
			deps.Listen = func(ctx context.Context) (*pgx.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			outbox, timers, waits := New(deps), clocktest.New(time.Time{}), make(chan time.Duration, 8)
			outbox.clock = timers
			setAfterIntentPassArmed(t, outbox, func(wait time.Duration) { waits <- wait })
			t.Cleanup(runOn(t, outbox))

			wait := testwait.Receive(t, "the pass that left the post waiting to choose when it comes back", waits)
			if held, sends := intentByID(t, rig.database, intent.ID), listener.allSends(); held.State != model.IntentPending || len(sends) != 0 {
				t.Fatalf("the first pass left %+v with the sends %v, want the post waiting and nothing sent", held, sends)
			}
			if !row.inTheTry {
				goesOn()
			}
			timers.Advance(wait)
			if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != row.state {
				t.Errorf("the post ended as %+v, want it %s", settled, row.state)
			}
			if sends := listener.sendsUnder(intent.DedupeID); len(sends) != row.sends {
				t.Errorf("the listener took %v under the post's key, want %d sends", sends, row.sends)
			}
		})
	}
}
