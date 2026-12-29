package outbox

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestADirectMessageBehindABackedOffOneWaitsForItsRetry: the intent pass keeps a lane's order
// across passes: an intent waits while an earlier intent of its lane - its owner, its target -
// waits out a back-off, so a later message never reaches the session before an earlier one
// (dispatch://INFRA-7343, R2: the owner's order). Two direct messages to s-behind are written
// before the outbox runs, and the stand-in answers s-behind's sends with an outage (a transport
// failure the relay retries); the outbox runs resting on a timer clock nothing moves but the
// test. A direct message's event has no owner, so no batch chain carries its intent: the intent
// pass relays both, on s-behind's lane. The first message's send is taken and its intent backed
// off. The pass is then woken, as a batch's record or a new intent's notice wakes it, with the
// first intent still backed off and the second due: the listener takes no send under the second
// message's key, and its intent stays pending with no try counted. Once the stand-in takes sends
// and the first intent is due, s-behind's subject holds the two sends in the order of their
// writes, each once, and both intents read sent.
func TestADirectMessageBehindABackedOffOneWaitsForItsRetry(t *testing.T) {
	t.Parallel()
	const session = "s-behind"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	messages := make([]string, 2)
	intents := make([]model.DeliveryIntent, len(messages))
	for index := range intents {
		messages[index] = rig.directMessage(t, session, fmt.Sprintf("s-behind, direct message %d.", index+1))
		intents[index] = requireCommittedIntents(t, rig.database, messages[index], 1)[0]
	}
	timers := clocktest.New(time.Time{})
	// Each pass that ends with an intent backed off arms its timer to that back-off
	// (nextIntentPass), which is how the test reads that a pass has ended. The outbox is built
	// here rather than through the rig, so the seam is set before Run starts.
	var arms atomic.Int64
	outbox := New(rig.deps(t))
	outbox.clock = timers
	outbox.afterIntentPassArmed = func(time.Duration) { arms.Add(1) }
	t.Cleanup(runOn(t, outbox))

	awaitFailedTry(t, rig.database, intents[0].ID, 1)
	// The first back-off is retry.BaseDelay on the database's clock, which no clock of the test
	// moves: it is lengthened, so the first intent is still backed off when the pass below reads.
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1
	`, intents[0].ID); err != nil {
		t.Fatalf("lengthen the back-off of the first message's intent: %v", err)
	}
	// The second message's event is published, so its intent is the intent pass's to relay
	// (intentPassEligibleSQL) when the pass below reads.
	second := eventOfPost(t, rig.database, "message.created", messages[1])
	waitFor(t, fmt.Sprintf("the second message's event %d published", second), func() bool {
		return publishedAt(t, rig.database, second) != nil
	})

	// The pass that relayed the first intent has ended, and with it every relay it started. One
	// pass more is woken then, and read as ended once it armed its timer: the passes of one outbox
	// run one at a time, so it began after the first intent was backed off.
	waitFor(t, "the pass that backed the first message's intent off to end", func() bool { return arms.Load() > 0 })
	passes := arms.Load()
	outbox.signalIntents()
	waitFor(t, "the pass the wake ran to end", func() bool { return arms.Load() > passes })
	if first := intentByID(t, rig.database, intents[0].ID); first.State != model.IntentPending || first.NextAttemptAt == nil {
		t.Fatalf("the first message's intent reads %+v after the pass, want it still pending and backed off", first)
	}
	if sends := listener.sendsUnder(intents[1].DedupeID); len(sends) > 0 {
		t.Fatalf("the listener took %v under the second message's key while the first message's intent waited out its back-off, "+
			"want none: the later message would reach %s before the earlier one", sends, session)
	}
	if held := intentByID(t, rig.database, intents[1].ID); held.State != model.IntentPending || held.AttemptCount != 0 ||
		held.LastError != nil || held.NextAttemptAt != nil {
		t.Fatalf("the second message's intent reads %+v behind the first one's back-off, want it pending with no try counted", held)
	}

	listener.answer(session, answersStored)
	dueIntent(t, rig.database, intents[0].ID)
	awaitFiring(t, timers, "the two messages settled once the listener takes sends", func() bool {
		for _, intent := range intents {
			if intentByID(t, rig.database, intent.ID).State == model.IntentPending {
				return false
			}
		}
		return true
	})
	rig.requireSentInOrder(t, session, intents)
}

func TestUntriedDeliberateIntentDoesNotExpireWhileEarlierDeliveryRetries(t *testing.T) {
	t.Parallel()
	stream, rig, box, _ := newDeliberateDebtRig(t)
	const target = "session:S"
	earlier := writeDebtTestMessage(t, rig, target, "Earlier deliberate mail to S.")
	execDebtTest(t, rig, `update events set published_at = now() where id = $1`, *earlier.EventID)
	stream.refuse(t, "notifications.agent.")
	runDebtIntentPass(t, box)
	tried := intentByID(t, rig.database, earlier.ID)
	if tried.State != model.IntentPending || tried.FirstTriedAt == nil ||
		tried.AttemptCount != 1 || tried.NextAttemptAt == nil || tried.LastError == nil {
		t.Fatalf("the earlier delivery = %+v; want one real send failure and a pending retry", tried)
	}
	stream.captureAgain(t)
	execDebtTest(t, rig, `update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, earlier.ID)

	later := writeDebtTestMessage(t, rig, target, "Later deliberate mail to S.")
	if earlier.EventOwner != "issue:"+relayIssue || later.EventOwner != earlier.EventOwner ||
		earlier.Target != later.Target || earlier.EventSeq >= later.EventSeq {
		t.Fatalf("earlier = %+v, later = %+v; want ordered intents of the same issue and recipient", earlier, later)
	}
	execDebtTest(t, rig, `update events set published_at = now() where id = $1`, *later.EventID)
	runDebtIntentPass(t, box)
	if held := intentByID(t, rig.database, later.ID); held.State != model.IntentPending || held.FirstTriedAt != nil ||
		len(rig.listener.sendsUnder(later.DedupeID)) != 0 {
		t.Fatalf("the fresh later intent = %+v; want it still held without a first try", held)
	}
	execDebtTest(t, rig, `update delivery_intents set created_at = now() - interval '25 hours' where id = $1`, later.ID)
	runDebtIntentPass(t, box)
	held := intentByID(t, rig.database, later.ID)
	if sends := rig.listener.sendsUnder(later.DedupeID); held.State != model.IntentPending ||
		held.FirstTriedAt != nil || held.SettledAt != nil || len(sends) != 0 {
		t.Fatalf("the aged later intent %s settled as %s with error %v and sends %v; want it still pending before its first send",
			held.ID, held.State, held.LastError, sends)
	}
	dueIntent(t, rig.database, earlier.ID)
	runDebtIntentPass(t, box)
	requireDebtTestSend(t, rig, earlier)
	requireDebtTestSend(t, rig, later)
	sends := rig.listener.allSends()
	if len(sends) != 2 || sends[0].key != earlier.DedupeID || sends[1].key != later.DedupeID {
		t.Fatalf("JetStream acknowledged %v; want earlier then later, once each", sends)
	}
}

func TestRoutineIntentBackoffDoesNotBlockDeliberateMail(t *testing.T) {
	t.Parallel()
	const session = "s-intent-delivery-class"
	const target = "session:" + session
	const earlierBody = "Earlier mail."
	for _, tc := range []struct {
		name       string
		mention    bool
		fromAuthor bool
		acrossPass bool
		adopt      bool
		batch      bool
		deliberate bool
		legacy     bool
	}{
		{name: "same_pass_message_requester"},
		{name: "same_pass_mention_requester", mention: true},
		{name: "backoff_mention_author", mention: true, fromAuthor: true, acrossPass: true},
		{name: "adopted_message_requester", adopt: true},
		{name: "event_batch_message_author", fromAuthor: true, batch: true},
		{name: "deliberate_order", deliberate: true},
		{name: "unknown_requester_backoff", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var unavailable atomic.Bool
			var earlierKey atomic.Pointer[string]
			unavailable.Store(true)
			listener := newStandInListenerWithRefusal(t, map[string]string{session: answersStored}, nil,
				func(send listenerwire.SendRequest) bool {
					if !unavailable.Load() {
						return false
					}
					if tc.deliberate {
						key := earlierKey.Load()
						return key != nil && send.IdempotencyKey == *key && send.ControllerDelivery == contracts.ControllerDeliveryDeliberate
					}
					return send.GuardAutomaticDelivery && send.ControllerDelivery == contracts.ControllerDeliveryRoutine
				})
			rig := newRelayRig(t, listener, func(input *api.DepsInput) {
				input.ControllerDeliveryGate = true
			})
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			writeMessage := func(body string) string {
				t.Helper()
				return createdID(t, body, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
					map[string]any{"body": body, "target": target, "delivery": "steer"}))
			}
			var earlierPost string
			posts, attempts, postColumn := "messages", "message_deliveries", "message_id"
			if tc.mention {
				earlierPost = rig.mention(t, earlierBody, nil, target)
				posts, attempts, postColumn = "comments", "comment_deliveries", "comment_id"
			} else {
				earlierPost = writeMessage(earlierBody)
			}
			if !tc.deliberate {
				actor := `{"kind":"system","id":"dispatch"}`
				if tc.legacy {
					actor = `{"kind":"legacy","id":"dispatch"}`
				}
				if tc.fromAuthor {
					exec(`update `+posts+` set author = $2::jsonb where id = $1`, earlierPost, actor)
					exec(`update `+attempts+` set requested_by = null where `+postColumn+` = $1`, earlierPost)
				} else {
					exec(`update `+attempts+` set requested_by = $2::jsonb where `+postColumn+` = $1`, earlierPost, actor)
				}
			}
			earlier := requireCommittedIntents(t, rig.database, earlierPost, 1)[0]
			earlierKey.Store(&earlier.DedupeID)
			if tc.adopt {
				exec(`delete from delivery_intents where id = $1`, earlier.ID)
				exec(`update message_deliveries set created_at = now() - $2::interval, claimed_at = now() - $2::interval
				      where message_id = $1 and attempt = 1`, earlierPost, 2*model.DeliveryClaimLapse)
			}

			box := holding(t, rig.deps(t))
			runPass := func(adopt bool) {
				t.Helper()
				_, failed, fenced, adopted := box.relayDueIntents(ctx, unfenced{}, adopt)
				if failed || fenced || adopted.failed || (adopt && adopted.took != 1) {
					t.Fatalf("intent pass: failed=%t fenced=%t adoption=%+v", failed, fenced, adopted)
				}
			}
			publish := func(intent model.DeliveryIntent) {
				t.Helper()
				if intent.EventID == nil {
					t.Fatalf("no event on intent %+v", intent)
				}
				exec(`update events set published_at = now() where id = $1`, *intent.EventID)
			}
			checkBackoff := func() {
				t.Helper()
				got := intentByID(t, rig.database, earlier.ID)
				sends := listener.sendsUnder(earlier.DedupeID)
				if got.State != model.IntentPending || got.AttemptCount != 1 || got.FirstTriedAt == nil ||
					got.NextAttemptAt == nil || got.LastError == nil ||
					len(sends) != 1 || sends[0].answered != sendOutage || sends[0].session != session {
					t.Fatalf("earlier intent = %+v, listener sends = %v; want one refused send and a pending retry", got, sends)
				}
			}
			lengthenBackoff := func() {
				t.Helper()
				exec(`update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, earlier.ID)
			}
			if !tc.batch {
				publish(earlier)
			}
			if tc.acrossPass {
				runPass(false)
				checkBackoff()
				lengthenBackoff()
			}
			if tc.legacy {
				lengthenBackoff()
			}
			later := requireCommittedIntents(t, rig.database, writeMessage("Later deliberate mail."), 1)[0]
			if earlier.EventOwner == "" || earlier.EventOwner != later.EventOwner ||
				earlier.Target != target || later.Target != target || earlier.EventSeq >= later.EventSeq {
				t.Fatalf("earlier = %+v, later = %+v; want ordered intents of the same owner and target %s", earlier, later, target)
			}
			if tc.batch {
				if end := box.scan(ctx, unfenced{}); end.fenced || end.natsLost {
					t.Fatalf("the event scan ended %+v", end)
				}
			} else {
				publish(later)
				runPass(tc.adopt)
			}
			if tc.adopt {
				adopted := requireCommittedIntents(t, rig.database, earlierPost, 1)[0]
				if adopted.ID == earlier.ID || adopted.DedupeID != earlier.DedupeID ||
					adopted.EventOwner != earlier.EventOwner || adopted.Target != earlier.Target ||
					adopted.EventSeq != earlier.EventSeq {
					t.Fatalf("adopted = %+v, earlier = %+v; want a new intent for the same send and ordering position", adopted, earlier)
				}
				earlier = adopted
			}
			if tc.legacy {
				got := intentByID(t, rig.database, earlier.ID)
				if got.State != model.IntentPending || got.FirstTriedAt != nil || len(listener.sendsUnder(earlier.DedupeID)) != 0 {
					t.Fatalf("earlier intent with unknown requester = %+v; want it pending and untried", got)
				}
				rig.requireSentInOrder(t, session, []model.DeliveryIntent{later})
				return
			}
			checkBackoff()
			if tc.deliberate {
				lengthenBackoff()
				runPass(false)
				got := intentByID(t, rig.database, later.ID)
				if sends := listener.sendsUnder(later.DedupeID); len(sends) != 0 || got.State != model.IntentPending ||
					got.AttemptCount != 0 || got.FirstTriedAt != nil {
					t.Fatalf("later deliberate intent = %+v, sends = %v; want it waiting untried behind earlier deliberate mail", got, sends)
				}
				unavailable.Store(false)
				dueIntent(t, rig.database, earlier.ID)
				runPass(false)
				rig.requireSentInOrder(t, session, []model.DeliveryIntent{earlier, later})
				return
			}
			rig.requireSentInOrder(t, session, []model.DeliveryIntent{later})
		})
	}
}

func TestMentionRetryReplansAnIntentSelectedUnderItsOldClass(t *testing.T) {
	t.Parallel()
	const session = "s-retry-reclassifies"
	const target = "session:" + session
	for _, tc := range []struct {
		name      string
		batch     bool
		sameClass bool
		pastBound bool
	}{
		{name: "intent_pass"},
		{name: "event_batch", batch: true},
		{name: "same_class", sameClass: true},
		{name: "routine_past_bound_retried_as_deliberate", pastBound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			write := func(body string) model.DeliveryIntent {
				t.Helper()
				post := rig.mention(t, body, nil, target)
				if !tc.sameClass {
					exec(`update comment_deliveries set requested_by = '{"kind":"system","id":"dispatch"}'
					      where comment_id = $1 and target = $2 and attempt = 1`, post, target)
				}
				intent := requireCommittedIntents(t, rig.database, post, 1)[0]
				if !tc.batch {
					exec(`update events set published_at = now() where id = $1`, *intent.EventID)
				}
				return intent
			}
			first := write("A mention whose requester changes before the relay claims it.")
			next := write("A later mention in the original lane.")
			exec(`update delivery_intents set claimed_at = now() - $2::interval where id = $1`, first.ID, 2*model.DeliveryClaimLapse)
			exec(`update comment_deliveries set claimed_at = (select claimed_at from delivery_intents where id = $2)
			      where comment_id = $1 and target = $3 and attempt = 1`, first.PostID, first.ID, target)
			if tc.pastBound {
				ageIntent(t, rig.database, first.ID, model.IntentMaxRetryAge)
			}

			selected, resume := make(chan model.DeliveryIntent, 1), make(chan struct{})
			var paused atomic.Bool
			deps := rig.deps(t)
			deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				if intent.ID == first.ID && paused.CompareAndSwap(false, true) {
					selected <- intent
					select {
					case <-resume:
					case <-ctx.Done():
						return model.IntentOutcome{}, ctx.Err()
					}
				}
				return rig.relay(ctx, intent, turn, fence)
			}
			box := holding(t, deps)
			run := func() error {
				if tc.batch {
					end, err := scanBatch(ctx, box.deps, unfenced{}, box.instance)
					if err == nil && (end.fenced || end.natsLost) {
						err = fmt.Errorf("event batch ended %+v", end)
					}
					return err
				}
				again, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false)
				if failed || fenced || !again {
					return fmt.Errorf("intent pass: again=%t failed=%t fenced=%t", again, failed, fenced)
				}
				return nil
			}
			ended := make(chan error, 1)
			go func() { ended <- run() }()
			stale := testwait.Receive(t, "the first mention selected before its Retry", selected)
			wantBefore := contracts.ControllerDeliveryRoutine
			if tc.sameClass {
				wantBefore = contracts.ControllerDeliveryDeliberate
			}
			if stale.ControllerDelivery != wantBefore || stale.ClaimedAt == nil || stale.GivesUp() != tc.pastBound ||
				stale.FirstTriedAt != nil || stale.AttemptCount != 0 {
				t.Fatalf("UNKNOWN: selected mention = %+v; want class %q, a lapsed claim, and past bound = %t",
					stale, wantBefore, tc.pastBound)
			}
			response := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+first.PostID+"/deliveries",
				map[string]any{"target": target, "delivery": first.Delivery})
			if attempt := createdAttempt(t, "the mention Retry", response); attempt != first.Attempt {
				t.Fatalf("Retry returned attempt %d, want it to reuse %d", attempt, first.Attempt)
			}
			retried := requireCommittedIntents(t, rig.database, first.PostID, 1)[0]
			attempt := commentAttempt(t, rig.database, first.PostID, target, first.Attempt)
			if retried.ID != first.ID || retried.DedupeID != first.DedupeID ||
				retried.ControllerDelivery != contracts.ControllerDeliveryDeliberate ||
				retried.ClaimedAt == nil || !retried.ClaimedAt.After(*stale.ClaimedAt) ||
				attempt.claimedAt == nil || !attempt.claimedAt.Equal(*retried.ClaimedAt) {
				t.Fatalf("after Retry: intent = %+v, attempt = %+v; want the same intent and key with a new mirrored claim", retried, attempt)
			}
			close(resume)
			if err := testwait.Receive(t, "the old lane completing", ended); err != nil {
				t.Fatal(err)
			}
			if tc.sameClass {
				rig.requireSentInOrder(t, session, []model.DeliveryIntent{first, next})
				return
			}
			got := intentByID(t, rig.database, first.ID)
			attempt = commentAttempt(t, rig.database, first.PostID, target, first.Attempt)
			if sends := listener.sendsUnder(first.DedupeID); len(sends) != 0 || got.State != model.IntentPending ||
				got.FirstTriedAt != nil || got.LastError != nil || got.AttemptCount != 0 || got.NextAttemptAt != nil ||
				got.ClaimedAt == nil || !got.ClaimedAt.Equal(*retried.ClaimedAt) ||
				attempt.claimedAt == nil || !attempt.claimedAt.Equal(*retried.ClaimedAt) {
				t.Fatalf("after the stale selection: intent = %+v, attempt = %+v, sends = %v; want the Retry's claim left pending and untried", got, attempt, sends)
			}
			rig.requireSentInOrder(t, session, []model.DeliveryIntent{next})
			if tc.batch {
				subjects, attempts := publishedDestinations(t, rig.database, *first.EventID)
				if publishedAt(t, rig.database, *first.EventID) != nil || attempts != 0 || slices.Contains(subjects, intentSubject(first.ID)) {
					t.Fatalf("event for the reclassified intent was recorded as published or tried: subjects=%v attempts=%d", subjects, attempts)
				}
				var owed []string
				if err := rig.database.Pool.QueryRow(ctx, `select owed_keys from events where id = $1`, *first.EventID).Scan(&owed); err != nil {
					t.Fatal(err)
				}
				recipient := contracts.LegacyAgentSubject(session)
				if !slices.Contains(owed, recipient) || slices.Contains(owed, routineOutboxKey(recipient)) {
					t.Fatalf("reclassified event owes %v; want its deliberate recipient %q and no routine debt to that recipient", owed, recipient)
				}
				dueNow(t, rig.database, *first.EventID)
			}
			if err := run(); err != nil {
				t.Fatal(err)
			}
			rig.requireSentInOrder(t, session, []model.DeliveryIntent{next, first})
		})
	}
}
