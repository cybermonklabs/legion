package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// What one pass of the holder's intent pass costs, and when it runs again. Each statement is
// named by a fragment of its own SQL, read off the pool the pass runs on
// (storetest.StatementArgsRecorder, Deps.IntentStore).
const (
	// adoptionRead is readOwedAttempts, the adoption's read of the attempts an older build left:
	// its union of both attempt tables, ordered by the created_at the union selects eleventh.
	adoptionRead = "order by 11"
	// passRead is loadDuePassIntents, the pass's read of the intents due now, which no other
	// statement of this package tests D2's newest rule in.
	passRead = "from delivery_intents newer"
)

// TestAnOrdinaryPassRunsNoAdoptionRead: the adoption is not what an ordinary pass costs. Every
// batch that got as far as its record wakes the pass (publishBatch), and so does every insert of
// intents, so a deployment under load runs passes constantly; the adoption's read goes over the
// pending rows of both attempt tables and the posts behind them, and finds something only where a
// build before the delivery intents left an attempt behind. So it runs at the hold's first pass,
// where what such a build left is already there to be found, and afterwards once in adoptEvery:
// this test's clock stands still, so no later pass owes it.
func TestAnOrdinaryPassRunsNoAdoptionRead(t *testing.T) {
	t.Parallel()
	const session = "s-pass-cost"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	tracer := &storetest.StatementArgsRecorder{}
	deps := rig.deps(t)
	// The pass's own statements run on this pool (Deps.IntentStore), the API's in cmd/dispatch;
	// here it is a traced pool of the rig's own database, so the tracer sees the pass's reads and
	// nothing the request made.
	deps.IntentStore = tracedStore(t, rig.database, tracer)
	_, atRest := rig.runRelayOn(t, deps, clocktest.New(time.Time{}))
	atRest("the holder resting after the pass of its first hold")
	waitFor(t, "the first pass's adoption read", func() bool { return len(tracer.Matching(adoptionRead)) > 0 })
	adoptions := len(tracer.Matching(adoptionRead))
	if adoptions != 1 {
		t.Fatalf("the hold's first pass ran the adoption's read %d times, want the one it owes", adoptions)
	}
	passes := len(tracer.Matching(passRead))

	// A write of this build: the comment commits its mention's intent, the batch publishes the
	// event and the pass is woken by both.
	comment := rig.mention(t, "A mention of this build, which leaves no attempt to adopt.", nil, "session:"+session)
	// The outbox runs already, so its relay may have settled the intent before this read: it is
	// read as it is, not required pending (requireCommittedIntents).
	intents := intentsOfPost(t, rig.database, comment)
	if len(intents) != 1 {
		t.Fatalf("the mention committed %d delivery intents (%+v), want 1", len(intents), intents)
	}
	awaitIntentSettled(t, rig.database, intents[0].ID)
	atRest("the holder resting once the mention had been sent")

	if ran := len(tracer.Matching(passRead)); ran <= passes {
		t.Fatalf("the pass read the intents due %d times after the mention and %d before it, want more: "+
			"no ordinary pass ran, so this case measures nothing", ran, passes)
	}
	if ran := len(tracer.Matching(adoptionRead)); ran != adoptions {
		t.Fatalf("the passes a write of this build woke ran the adoption's read %d times, want the %d of the "+
			"hold's first pass alone: the adoption is what every pass under load would pay for", ran, adoptions)
	}
}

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
	laterExec(t, rig.database, "the earlier event held unpublished", `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
	`, eventOfPost(t, rig.database, "comment.created", earlier))
	laterExec(t, rig.database, "the two mentions' events, published", `
		update event_delivery_state set published_at = now() where id = any($1)
	`, []int64{*held.EventID, *behind.EventID})
	laterExec(t, rig.database, "a full batch of mentions beside the held one", `
		insert into delivery_intents (event_id, event_owner, event_seq, post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, created_at)
		select event_id, event_owner, event_seq, post_kind, post_id, 'session:s-held-' || n, attempt, 's-held-' || n, reason, delivery, dedupe_id || n, created_at
		from delivery_intents, generate_series(1, $2::int) n where id = $1
	`, held.ID, batchSize)

	outbox := holding(t, rig.deps(t))
	again, failed, fenced, _ := outbox.relayDueIntents(ctx, unfenced{}, false)
	if !again || failed || fenced {
		t.Errorf("the pass that sent T-2's mention answered again=%t failed=%t fenced=%t, want it due again alone", again, failed, fenced)
	}
	if sends := listener.allSends(); len(sends) != 1 || sends[0].session != free {
		t.Errorf("the listener took %v, want T-2's mention alone, from behind the %d that wait", sends, batchSize+1)
	}
	if again, failed, fenced, _ = outbox.relayDueIntents(ctx, unfenced{}, false); again || failed || fenced {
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
			laterExec(t, rig.database, "the earlier event held unpublished", `
				update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
			`, earlier)
			laterExec(t, rig.database, "the three mentions' events, published", `
				update event_delivery_state set published_at = now() where id = any($1)
			`, []int64{*first.EventID, *waiting.EventID, *second.EventID})
			copies := batchSize - 2
			if row.backOff {
				copies = batchSize - 1
				laterExec(t, rig.database, "the first mention's back-off", `
					update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1
				`, first.ID)
			}
			laterExec(t, rig.database, "a full first read with the mention that waits", `
				insert into delivery_intents (event_id, event_owner, event_seq, post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, created_at)
				select event_id, event_owner, event_seq, post_kind, post_id, 'session:s-waiting-' || n, attempt, 's-waiting-' || n, reason, delivery, dedupe_id || n, created_at
				from delivery_intents, generate_series(1, $2::int) n where id = $1
			`, waiting.ID, copies)

			gate, passed := storetest.NewStatementGate(), false
			gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, intentPassCursorSQL) }, func(context.Context, *pgx.Conn) {
				passed = true
				laterExec(t, rig.database, "the end of the back-off and the earlier event's publish", `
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
			if _, failed, fenced, _ := outbox.relayDueIntents(ctx, unfenced{}, false); failed != row.relayFails || fenced {
				t.Fatalf("the pass that read on answered failed=%t fenced=%t, want failed=%t", failed, fenced, row.relayFails)
			}
			if !passed {
				t.Fatal("the pass did not read on behind its full first read")
			}
			if sends := listener.allSends(); len(sends) != 0 {
				t.Errorf("the listener took %v from the pass that read on, want none: s-both's first mention goes before its second", sends)
			}
			laterExec(t, rig.database, "the end of the batch that waited", `delete from delivery_intents where event_id = $1`, *waiting.EventID)
			if _, failed, fenced, _ := outbox.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
				t.Fatalf("the next pass answered failed=%t fenced=%t", failed, fenced)
			}
			rig.requireSentInOrder(t, both, []model.DeliveryIntent{first, second})
		})
	}
}

// TestAPassThatCanSettleNothingWaitsRatherThanRunningAgainAtOnce: a pass that settled nothing
// arms its timer for a wait, never for no wait at all. An intent can be due and stay due - its
// attempt is another sender's while that sender's claim is live (relayAttemptState.heldByOther in
// internal/dispatch/api), or the copy rule holds its key behind an earlier event - and a pass
// armed for the moment in the past it just read would run again at once, and again, each time
// over the same rows: it waits retry.BaseDelay instead, as a scan that failed does. The relay
// defers an intent whose attempt another sender holds to that claim's lapse, so the pass waits for
// the lapse rather than running every retry.BaseDelay until it: an intent no relay tried, 30 hours
// after its commit, is past its first day but inside its window, and one 73 hours after its commit
// is past its window, yet the relay settles nothing of an attempt another sender holds.
func TestAPassThatCanSettleNothingWaitsRatherThanRunningAgainAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		committed time.Duration
	}{
		{name: "an intent committed now"},
		{name: "an untried intent 30 hours after its commit", committed: 30 * time.Hour},
		{name: "an untried intent past its window", committed: 73 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			const session = "s-held-attempt"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			alice := model.Actor{Kind: "user", ID: "alice"}
			target := "session:" + session
			author, err := json.Marshal(alice)
			if err != nil {
				t.Fatalf("encode the message's author: %v", err)
			}

			message := uuid.NewString()
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into messages (id, issue_key, author, body, target) values ($1, $2, $3, $4, $5)
			`, message, relayIssue, author, "A message another sender holds.", target); err != nil {
				t.Fatalf("seed the message: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, claimed_at)
				values ($1, 1, 'steer', $2, 'pending', $3, now())
			`, message, session, author); err != nil {
				t.Fatalf("seed the attempt the other sender holds: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into delivery_intents (
					post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id,
					claimed_at, next_attempt_at, created_at
				)
				values ('message', $1, $2, 1, $3, 'direct', 'steer', $4, now() - interval '5 minutes',
					now() - interval '1 minute', now() - make_interval(secs => $5))
			`, message, target, session, message+":steer", row.committed.Seconds()); err != nil {
				t.Fatalf("seed the due intent of that attempt: %v", err)
			}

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
			if first := armed()[0]; first < retry.BaseDelay {
				t.Fatalf("the pass armed its timer for %s with the intent it settled nothing of still due, want at least %s: "+
					"armed for no wait it runs again at once, over the same rows, for as long as that intent is held", first, retry.BaseDelay)
			}
			atRest("the holder resting with the due intent left to the sender that holds its attempt")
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
			if attempt := messageAttempt(t, rig.database, message, 1); attempt.state != model.DeliveryStatePending {
				t.Fatalf("the attempt another sender holds reads %s, want it left pending for that sender", attempt.state)
			}
			var next, lapse time.Time
			if err := rig.database.Pool.QueryRow(ctx, `
				select (select next_attempt_at from delivery_intents where post_id = $1),
				       (select claimed_at + `+model.DeliveryClaimLapseInterval+` from message_deliveries
				        where message_id = $2 and attempt = 1)
			`, message, message).Scan(&next, &lapse); err != nil {
				t.Fatalf("read the intent's next try and the other sender's claim lapse: %v", err)
			}
			if !next.Equal(lapse) {
				t.Fatalf("the relay deferred the intent to %s, want the other sender's claim lapse %s: a moment already "+
					"past has the pass run again every %s until that claim lapses", next, lapse, retry.BaseDelay)
			}
		})
	}
}
