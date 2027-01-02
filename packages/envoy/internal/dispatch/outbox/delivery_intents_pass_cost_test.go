package outbox

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAPassReadsOnBehindAFullBatchThatWaits: more than a batch of T-1's mentions wait, each due,
// behind an earlier event of T-1 that stays unpublished (copyrule.Holder). A mention on T-2, which
// comes behind them in the pass's order, goes out in the same pass. The next pass settles nothing
// and is not due again at once.
func TestAPassReadsOnBehindAFullBatchThatWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const free = "s-free"
	listener := newStandInListener(t, map[string]string{free: answersStored}, nil)
	rig := newRelayRig(t, listener)
	seedSecondIssue(t, rig.database, "T-2")
	mention := func(issue, session string) model.DeliveryIntent {
		t.Helper()
		comment := createdID(t, "the comment on "+issue, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "@" + session + " are you there?", "mentions": []map[string]any{{"target": "session:" + session, "delivery": "steer"}},
		}))
		return requireCommittedIntents(t, rig.database, comment, 1)[0]
	}
	earlier := rig.mention(t, "An earlier comment that names nobody.", nil)
	held := mention(relayIssue, "s-held-0")
	behind := mention("T-2", free)
	seedExec(t, rig.database, "the earlier event held unpublished", `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
	`, eventOfPost(t, rig.database, "comment.created", earlier))
	seedExec(t, rig.database, "the two mentions' events, published", `
		update event_delivery_state set published_at = now() where id = any($1)
	`, []int64{*held.EventID, *behind.EventID})
	seedQueuedBeside(t, rig.database, held, "s-held-", batchSize)

	outbox := holding(t, rig.deps(t))
	again, failed, fenced := outbox.relayDueIntents(ctx, unfenced{})
	if !again || failed || fenced {
		t.Errorf("the pass that sent T-2's mention answered again=%t failed=%t fenced=%t, want it due again alone", again, failed, fenced)
	}
	if sends := listener.allSends(); len(sends) != 1 || sends[0].session != free {
		t.Errorf("the listener took %v, want T-2's mention alone, from behind the %d that wait", sends, batchSize+1)
	}
	if again, failed, fenced = outbox.relayDueIntents(ctx, unfenced{}); again || failed || fenced {
		t.Errorf("the pass that can settle nothing answered again=%t failed=%t fenced=%t, want none", again, failed, fenced)
	}
	var waiting int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from delivery_intents where event_id = $1 and state = 'pending' and next_attempt_at is null
	`, held.EventID).Scan(&waiting); err != nil {
		t.Fatalf("count the mentions that wait: %v", err)
	}
	if waiting != batchSize+1 {
		t.Errorf("%d of T-1's mentions wait untried, want all %d", waiting, batchSize+1)
	}
}

// TestAPassThatReadsOnKeepsASessionsOrder: s-both has two mentions on T-1, one on each side of the
// full batch that a pass reads first. The first is no intent that the pass sends then: it waits for
// an earlier event of T-1, as the batch does, or it waits out a back-off, so the first read leaves
// it out, or its relay answers an error, which writes no back-off; that one is the batch's last. By
// the pass's second read that event is published and the back-off has ended, so nothing holds the
// second mention any more but the first, which this pass does not read again. The pass sends
// neither. The next one sends both, in their order.
func TestAPassThatReadsOnKeepsASessionsOrder(t *testing.T) {
	t.Parallel()
	const both, target = "s-both", "session:s-both"
	for _, row := range []struct {
		name       string
		backOff    bool
		relayFails bool
	}{
		{name: "behind an earlier event that is published between the two reads"},
		{name: "in a back-off that ends between the two reads", backOff: true},
		{name: "behind an error of its own relay", relayFails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			listener := newStandInListener(t, map[string]string{both: answersStored}, nil)
			rig := newRelayRig(t, listener)
			intentOf := func(comment string) model.DeliveryIntent {
				t.Helper()
				return requireCommittedIntents(t, rig.database, comment, 1)[0]
			}
			words := relayIssue
			if row.relayFails {
				words = "T-2"
				seedSecondIssue(t, rig.database, words)
			}
			mentionOn := func(issue, body, target string) model.DeliveryIntent {
				t.Helper()
				return intentOf(createdID(t, "the comment "+body, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]any{"body": body, "mentions": []map[string]any{{"target": target}}})))
			}
			earlier := eventOfPost(t, rig.database, "comment.created", rig.mention(t, "An earlier comment that names nobody.", nil))
			first := mentionOn(words, "s-both, the first word.", target)
			waiting := mentionOn(relayIssue, "s-waiting-0, a word.", "session:s-waiting-0")
			second := mentionOn(words, "s-both, the second word.", target)
			seedExec(t, rig.database, "the earlier event held unpublished", `
				update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
			`, earlier)
			seedExec(t, rig.database, "the three mentions' events, published", `
				update event_delivery_state set published_at = now() where id = any($1)
			`, []int64{*first.EventID, *waiting.EventID, *second.EventID})
			copies := batchSize - 2
			if row.backOff {
				copies = batchSize - 1
				seedExec(t, rig.database, "the first mention's back-off", `
					update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1
				`, first.ID)
			}
			seedQueuedBeside(t, rig.database, waiting, "s-waiting-", copies)

			gate, passed := storetest.NewStatementGate(), false
			gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, intentPassCursorSQL) }, func(context.Context, *pgx.Conn) {
				passed = true
				seedExec(t, rig.database, "the end of the back-off and the earlier event's publish", `
					with due as (update delivery_intents set next_attempt_at = null where id = $2)
					update event_delivery_state set published_at = now(), next_attempt_at = null where id = $1
				`, earlier, first.ID)
			})
			deps := rig.deps(t)
			deps.Store = tracedStore(t, rig.database, gate)
			relay := deps.Intents
			deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				if row.relayFails && !passed {
					return model.IntentOutcome{}, errors.New("the relay could not read the post")
				}
				return relay(ctx, intent, turn, fence)
			}
			outbox := holding(t, deps)
			if _, failed, fenced := outbox.relayDueIntents(ctx, unfenced{}); failed != row.relayFails || fenced {
				t.Fatalf("the pass that read on answered failed=%t fenced=%t, want failed=%t", failed, fenced, row.relayFails)
			}
			if !passed {
				t.Fatal("the pass did not read on behind its full first read")
			}
			if sends := listener.allSends(); len(sends) != 0 {
				t.Errorf("the listener took %v from the pass that read on, want none: s-both's first mention goes before its second", sends)
			}
			seedExec(t, rig.database, "the end of the batch that waited", `delete from delivery_intents where event_id = $1`, *waiting.EventID)
			if _, failed, fenced := outbox.relayDueIntents(ctx, unfenced{}); failed || fenced {
				t.Fatalf("the next pass answered failed=%t fenced=%t", failed, fenced)
			}
			rig.requireSentInOrder(t, both, []model.DeliveryIntent{first, second})
		})
	}
}

// TestAPassThatCanSettleNothingWaitsRatherThanRunningAgainAtOnce: a pass that settled nothing
// arms its timer for a wait, never for no wait at all. An intent can be due and stay due, since the
// copy rule holds its key behind an earlier event that is not published, and a pass armed for the
// moment in the past it just read would run again at once, and again, each time over the same rows:
// it waits retry.BaseDelay instead, as a scan that failed does. An intent no relay tried, 30 hours
// after its commit, is past its first day but inside its window, and waits alike.
func TestAPassThatCanSettleNothingWaitsRatherThanRunningAgainAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		committed time.Duration
	}{
		{name: "an intent committed now"},
		{name: "an untried intent 30 hours after its commit", committed: 30 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "s-held-attempt"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			earlier := rig.mention(t, "An earlier comment that names nobody.", nil)
			post := rig.mention(t, "A mention behind it.", nil, "session:"+session)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			seedExec(t, rig.database, "the earlier event held unpublished", `
				update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
			`, eventOfPost(t, rig.database, "comment.created", earlier))
			seedExec(t, rig.database, "the mention's event as published", `
				update event_delivery_state set published_at = now() where id = $1
			`, *intent.EventID)
			ageIntent(t, rig.database, intent.ID, row.committed)
			seedExec(t, rig.database, "the mention as due", `
				update delivery_intents set next_attempt_at = now() - interval '1 minute' where id = $1
			`, intent.ID)

			var armsMu sync.Mutex
			var arms []time.Duration
			armed := func() []time.Duration {
				armsMu.Lock()
				defer armsMu.Unlock()
				return append([]time.Duration(nil), arms...)
			}
			outbox := New(rig.deps(t))
			outbox.clock = clocktest.New(time.Time{})
			setAfterIntentPassArmed(t, outbox, func(wait time.Duration) {
				armsMu.Lock()
				defer armsMu.Unlock()
				arms = append(arms, wait)
			})
			atRest := restReading(t, outbox)
			t.Cleanup(runOn(t, outbox))

			waitFor(t, "the intent pass to arm its timer", func() bool { return len(armed()) > 0 })
			atRest("the holder resting with the due intent held behind the earlier event")
			waits := armed()
			for index, wait := range waits {
				if wait < retry.BaseDelay {
					t.Fatalf("arm %d of %d was for %s (%v), want every one at least %s: the pass is arming for a moment it "+
						"has just read and settled nothing at", index+1, len(waits), wait, waits, retry.BaseDelay)
				}
			}
			if len(waits) > 12 {
				t.Fatalf("the intent pass armed its timer %d times while its clock stood still, want the few its own wakes "+
					"cause: it is running again at once with nothing changed", len(waits))
			}
			if sends, attempt := listener.allSends(), commentAttempt(t, rig.database, post, "session:"+session, 1); len(sends) != 0 || attempt.state != model.DeliveryStatePending {
				t.Fatalf("the listener took %v and the held attempt reads %s, want no send and the attempt pending", sends, attempt.state)
			}
		})
	}
}
