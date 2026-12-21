package outbox

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// where what such a build left is already there to be found, and afterwards only when the pass's
// own timer says an attempt has become one it can take (nextIntentPass) - never on the wake of a
// write of this build.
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

// TestAPassThatCanSettleNothingWaitsRatherThanRunningAgainAtOnce: a pass that settled nothing
// arms its timer for a wait, never for no wait at all. An intent can be due and stay due - its
// attempt is another sender's while that sender's claim is live (relayAttemptState.heldByOther in
// internal/dispatch/api), or the copy rule holds its key behind an earlier event - and a pass
// armed for the moment in the past it just read would run again at once, and again, each time
// over the same rows: it waits retry.BaseDelay instead, as a scan that failed does. The relay
// defers an intent whose attempt another sender holds to that claim's lapse, or to the intent's
// bound where that is still ahead and comes first (model.DeliveryIntent.RetryDeadline), so the
// pass waits for the lapse rather than running every retry.BaseDelay until it: an intent no
// relay tried, 30 hours after its commit, is past its first day but inside its window, and one 73
// hours after its commit is past its window, yet the relay settles nothing of an attempt another
// sender holds.
func TestAPassThatCanSettleNothingWaitsRatherThanRunningAgainAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// committed is how long before the pass the intent was committed.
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

			// The message's attempt is held by another sender: the claim on the attempt row is live
			// and is not the one its intent carries, so the relay leaves the attempt where it is,
			// sends nothing and counts no try.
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
			// The outbox is built here rather than through the rig, so the seam is set before Run starts.
			outbox := New(rig.deps(t))
			outbox.clock = clocktest.New(time.Time{})
			outbox.afterIntentPassArmed = func(wait time.Duration) {
				armsMu.Lock()
				defer armsMu.Unlock()
				arms = append(arms, wait)
			}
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
			// Each wake of the pass arms once - the hold's first turn, the LISTEN connection, the
			// intent's own insert, each batch the seeded issue's events made - and a pass that ran
			// again at once would have armed thousands of times by now, its clock never having moved.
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
