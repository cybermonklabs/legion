package outbox

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Both outbox paths keep a bare native stamp pending past the duplicate window.
// Routine work, recorded retries, and adopted attempts still expire at their bounds.
func TestOutboxPathsApplyRetryExpiry(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"event batch", "intent pass"} {
		for _, prior := range []struct {
			name              string
			tried, routine    bool
			count             int
			lastError         any
			committed, opened int
			hours             int
		}{
			{name: "routine never tried", routine: true, committed: 25, hours: 24},
			{name: "older attempt adopted without a recorded try", committed: 23, opened: 73, hours: 72},
			{name: "tried without a recorded answer", tried: true, committed: 73, hours: 24},
			{name: "tried with a recorded failure", tried: true, lastError: "service starting", committed: 73},
			{name: "older writer counted a retry", count: 3, lastError: "service starting", committed: 25},
			{
				name:  "adopted 50 hours after its attempt opened, tried at its adoption without a recorded answer",
				tried: true, committed: 23, opened: 73, hours: 72,
			},
		} {
			t.Run(path+"/"+prior.name, func(t *testing.T) {
				t.Parallel()
				const expiredSession, freshSession = "s-expired", "s-fresh"
				listener := newStandInListener(t, map[string]string{expiredSession: answersStored, freshSession: answersStored}, nil)
				rig := newRelayRig(t, listener)
				expiredPost := rig.mention(t, "The expired mention.", nil, "session:"+expiredSession)
				freshPost := rig.mention(t, "The fresh mention.", nil, "session:"+freshSession)
				expired := requireCommittedIntents(t, rig.database, expiredPost, 1)[0]
				if prior.routine {
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update comment_deliveries set requested_by = '{"kind":"system","id":"dispatch"}'
						where comment_id = $1 and attempt = 1
					`, expiredPost); err != nil {
						t.Fatalf("record the routine requester on the untried attempt: %v", err)
					}
				}
				fresh := requireCommittedIntents(t, rig.database, freshPost, 1)[0]
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update delivery_intents
					set created_at = now() - make_interval(hours => $4),
					    first_tried_at = case when $2 then now() - make_interval(hours => $4) else null end,
					    last_error = $3, attempt_count = $5
					where id = $1
				`, expired.ID, prior.tried, prior.lastError, prior.committed, prior.count); err != nil {
					t.Fatalf("age the expired intent: %v", err)
				}
				if prior.opened != 0 {
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update comment_deliveries set created_at = now() - make_interval(hours => $3)
						where comment_id = $1 and target = $2 and attempt = 1
					`, expiredPost, "session:"+expiredSession, prior.opened); err != nil {
						t.Fatalf("open the adopted intent's attempt before its adoption: %v", err)
					}
				}
				if path == "intent pass" {
					// A fresh first attempt is eligible for the pass only after its event is published.
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update events set published_at = now()
						where id = any($1::bigint[])
					`, []int64{eventOfPost(t, rig.database, "comment.created", expiredPost), eventOfPost(t, rig.database, "comment.created", freshPost)}); err != nil {
						t.Fatalf("publish the events for the intent pass: %v", err)
					}
				}
				box := holding(t, rig.deps(t))
				unknown := prior.tried && prior.opened == 0 && prior.lastError == nil
				if path == "event batch" {
					if end := box.scan(context.Background(), unfenced{}); (!unknown && end.failed) || end.fenced || end.natsLost {
						t.Fatalf("the event scan ended %+v", end)
					}
				} else {
					_, failed, fenced, _ := box.relayDueIntents(context.Background(), unfenced{}, false)
					if failed || fenced {
						t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
					}
				}

				// This same path and listener must take the fresh send; otherwise zero expired sends
				// would also be consistent with a test that never observed sends at all.
				if sends := listener.sendsUnder(fresh.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("the fresh control's sends = %v, want one stored send", sends)
				}
				if got := intentByID(t, rig.database, fresh.ID); got.State != model.IntentSent {
					t.Fatalf("the fresh control's intent = %+v, want sent", got)
				}
				if sends := listener.sendsUnder(expired.DedupeID); len(sends) != 0 {
					t.Fatalf("the expired intent's sends = %v, want none", sends)
				}
				got := intentByID(t, rig.database, expired.ID)
				attempt := commentAttempt(t, rig.database, expiredPost, "session:"+expiredSession, 1)
				if unknown {
					if got.State != model.IntentPending || got.FirstTriedAt == nil || got.AttemptCount != 0 ||
						got.LastError != nil || attempt.state != model.DeliveryStatePending || attempt.failure != nil ||
						commentReceipts(t, rig.database, expiredPost, "session:"+expiredSession, 1) != 0 {
						t.Fatalf("expired intent = %+v, attempt = %+v; want the stamp preserved and both rows pending without a receipt", got, attempt)
					}
					return
				}
				if got.State != model.IntentFailed || got.LastError == nil || attempt.state != model.DeliveryStateFailed ||
					attempt.failure == nil || *attempt.failure != *got.LastError {
					t.Fatalf("expired intent = %+v, attempt = %+v; want both failed with the same reason", got, attempt)
				}
				if prior.tried && prior.lastError == nil && !strings.Contains(*got.LastError, "may already have been delivered") {
					t.Fatalf("the prior send's outcome is unknown, but the failure says %q", *got.LastError)
				}
				if !prior.tried && prior.count == 0 && !strings.Contains(*got.LastError, "not sent") {
					t.Fatalf("the untried intent's failure = %q, want it to say not sent", *got.LastError)
				}
				if prior.lastError != nil && *got.LastError != prior.lastError.(string) {
					t.Fatalf("the expired intent's last error = %q, want %q verbatim", *got.LastError, prior.lastError)
				}
				if hours, named := boundHours(*got.LastError); prior.hours != 0 && (!named || hours != prior.hours) {
					t.Fatalf("the expired intent's failure = %q, want it to name its bound, %d hours", *got.LastError, prior.hours)
				}
				if receipts := commentReceipts(t, rig.database, expiredPost, "session:"+expiredSession, 1); receipts != 1 {
					t.Fatalf("the expired attempt has %d receipts, want one", receipts)
				}
			})
		}
	}
}

// Relay checks the deadline again after its send turn opens. A native deliberate intent
// remains eligible for its first send, including beyond the duplicate window. An adopted
// attempt settles without sending when the same wait crosses its original window.
func TestIntentRechecksExpiryAfterWaitingForItsTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		held    time.Duration
		adopted bool
	}{
		{name: "inside its first day"},
		{name: "held across its first day", held: model.IntentMaxRetryAge + time.Hour},
		{name: "native held past the duplicate window", held: model.IntentSendWindow + time.Hour},
		{name: "adopted held past its window", held: 23 * time.Hour, adopted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "s-turn-boundary"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			clock := clocktest.Held()
			rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
			post := rig.mention(t, "A mention waiting for its turn.", nil, "session:"+session)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			if row.adopted {
				execOne(t, rig, "open the older attempt 50 hours before adoption", `
					update comment_deliveries set created_at = now() - interval '50 hours'
					where comment_id = $1 and target = $2 and attempt = 1
				`, post, "session:"+session)
			}
			before := model.NewSendTurn(nil)
			t.Cleanup(func() { before.Release(false) })
			result := make(chan struct {
				outcome model.IntentOutcome
				err     error
			}, 1)
			go func() {
				outcome, err := rig.relay(t.Context(), intent, model.NewSendTurn(before), model.Fence{})
				result <- struct {
					outcome model.IntentOutcome
					err     error
				}{outcome, err}
			}()
			waitFor(t, "the relay to prepare the mention while its turn is held", func() bool {
				attempt := commentAttempt(t, rig.database, post, "session:"+session, 1)
				return attempt.sessionID != nil && *attempt.sessionID == session
			})
			if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 0 {
				t.Fatalf("the listener took %v while the turn was held", sends)
			}
			clock.StepWall(row.held)
			before.Release(true)
			answer := testwait.Receive(t, "the relay after its turn opens", result)
			if answer.err != nil || !answer.outcome.Settled {
				t.Fatalf("relay outcome = %+v, %v; want settled", answer.outcome, answer.err)
			}
			sends := listener.sendsUnder(intent.DedupeID)
			got := intentByID(t, rig.database, intent.ID)
			if row.adopted {
				if len(sends) != 0 || got.State != model.IntentFailed {
					t.Fatalf("past the boundary sends = %v, intent = %+v; want no send and failed", sends, got)
				}
				if got.LastError == nil {
					t.Fatalf("the failed intent records no failure, want one that names its window, 72 hours")
				}
				if hours, named := boundHours(*got.LastError); !named || hours != 72 {
					t.Fatalf("the failure reads %q, want it to name its window, 72 hours", *got.LastError)
				}
			} else if len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
				t.Fatalf("inside the boundary sends = %v, intent = %+v; want one stored send", sends, got)
			}
			if receipts := commentReceipts(t, rig.database, post, "session:"+session, 1); receipts != 1 {
				t.Fatalf("the attempt has %d receipts, want one", receipts)
			}
		})
	}
}

// An acknowledged message whose settlement lost the hold has no durable relay result.
// After the duplicate window the successor preserves the pending intent and its original stamp.
func TestExpiredPreviouslyTriedMessageRetainsUncertainOutcome(t *testing.T) {
	t.Parallel()
	const expiredSession, freshSession = "s-expired-message", "s-fresh-message"
	listener := newStandInListener(t, map[string]string{expiredSession: answersStored, freshSession: answersStored}, nil)
	rig := newRelayRig(t, listener)
	expiredPost := rig.directMessage(t, expiredSession, "A message whose answer was lost.")
	freshPost := rig.directMessage(t, freshSession, "A fresh message.")
	expired := requireCommittedIntents(t, rig.database, expiredPost, 1)[0]
	fresh := requireCommittedIntents(t, rig.database, freshPost, 1)[0]
	outcome, err := rig.relay(t.Context(), expired, nil, model.Fence{
		Hold: func(context.Context, pgx.Tx) error { return fmt.Errorf("the publisher hold was lost") },
	})
	if err == nil || outcome.Settled {
		t.Fatalf("the prior relay answered %+v, %v, want its settlement fenced", outcome, err)
	}
	if sends := listener.sendsUnder(expired.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the prior relay's sends = %v, want one stored send before settlement was fenced", sends)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update delivery_intents
		set created_at = now() - interval '73 hours', first_tried_at = now() - interval '73 hours'
		where id = $1
	`, expired.ID); err != nil {
		t.Fatalf("age the tried message's intent: %v", err)
	}
	if held := intentByID(t, rig.database, expired.ID); held.State != model.IntentPending || held.FirstTriedAt == nil {
		t.Fatalf("the prior try left intent %+v, want pending with its first-try time", held)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update events set published_at = now() where id = any($1::bigint[])
	`, []int64{eventOfPost(t, rig.database, "message.created", expiredPost), eventOfPost(t, rig.database, "message.created", freshPost)}); err != nil {
		t.Fatalf("publish the messages' events: %v", err)
	}
	box := holding(t, rig.deps(t))
	if _, failed, fenced, _ := box.relayDueIntents(context.Background(), unfenced{}, false); failed || fenced {
		t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
	}
	if sends := listener.sendsUnder(fresh.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the fresh control's sends = %v, want one stored send", sends)
	}
	if sends := listener.sendsUnder(expired.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the expired message's sends = %v, want only the prior stored send", sends)
	}
	got := intentByID(t, rig.database, expired.ID)
	attempt := messageAttempt(t, rig.database, expiredPost, 1)
	if got.State != model.IntentPending || got.FirstTriedAt == nil || got.AttemptCount != 0 || got.LastError != nil ||
		attempt.state != model.DeliveryStatePending || attempt.failure != nil ||
		attempt.sessionID == nil || *attempt.sessionID != expiredSession {
		t.Fatalf("expired intent = %+v, attempt = %+v; want the prior recipient and both rows still pending", got, attempt)
	}
	var receipts int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from events
		where type = 'message.delivery' and payload->>'message_id' = $1 and payload->>'attempt' = '1'
		  and payload->>'state' = 'failed'
	`, expiredPost).Scan(&receipts); err != nil {
		t.Fatalf("count the message's failed receipts: %v", err)
	}
	if receipts != 0 {
		t.Fatalf("the expired message has %d failed receipts, want none", receipts)
	}
}

// A message meant only for a session running now - one that asks for it with connected_only, or a
// typed model or thinking switch, which carries no mark - is not sent once a day has passed since
// its write, though no relay tried it: it settles failed, naming those 24 hours. An ordinary
// message as old beside them is still inside its window and is sent. So is a message with
// connected_only whose attempt an older build left as long ago: its day counts from its adoption.
func TestAMessageForARunningSessionIsNotSentAfterItsFirstDay(t *testing.T) {
	t.Parallel()
	for _, published := range []bool{false, true} {
		t.Run(fmt.Sprintf("events published before the outbox runs: %t", published), func(t *testing.T) {
			t.Parallel()
			const (
				markedSession, modelSession, effortSession = "s-marked", "s-model", "s-effort"
				ordinarySession, leftSession               = "s-ordinary", "s-left"
			)
			listener := newStandInListener(t, map[string]string{
				markedSession: answersStored, modelSession: answersStored, effortSession: answersStored, ordinarySession: answersStored,
				leftSession: answersStored,
			}, nil)
			rig := newRelayRig(t, listener)
			connectedOnly := func(session string) string {
				return createdID(t, "the message for a running session", dispatchAs(t, rig.handler, http.MethodPost,
					"/api/v1/agents/"+session+"/messages",
					map[string]any{"body": "Only if you are running now.", "delivery": "steer", "connected_only": true}))
			}
			marked, left := connectedOnly(markedSession), connectedOnly(leftSession)
			modelSwitch := rig.directMessage(t, modelSession, "/model claude-opus")
			effortSwitch := rig.directMessage(t, effortSession, "/effort high")
			ordinary := rig.directMessage(t, ordinarySession, "An ordinary message.")
			posts := []string{marked, modelSwitch, effortSwitch, ordinary}
			intents := make([]model.DeliveryIntent, len(posts))
			for index, post := range posts {
				intents[index] = requireCommittedIntents(t, rig.database, post, 1)[0]
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update delivery_intents set created_at = now() - interval '30 hours' where id = $1
				`, intents[index].ID); err != nil {
					t.Fatalf("age message %s's intent: %v", post, err)
				}
				if published {
					if _, err := rig.database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`,
						eventOfPost(t, rig.database, "message.created", post)); err != nil {
						t.Fatalf("publish message %s's event: %v", post, err)
					}
				}
			}
			execOne(t, rig, "take away the intent that an older build does not write",
				`delete from delivery_intents where id = $1`, requireCommittedIntents(t, rig.database, left, 1)[0].ID)
			execOne(t, rig, "age the attempt that an older build left", `
				update message_deliveries set created_at = now() - interval '30 hours', claimed_at = now() - interval '30 hours'
				where message_id = $1`, left)
			t.Cleanup(runOn(t, New(rig.deps(t))))

			adopted := testwait.Until(t, "the outbox to adopt the attempt that an older build left", func() (model.DeliveryIntent, bool) {
				intents := intentsOfPost(t, rig.database, left)
				if len(intents) == 0 {
					return model.DeliveryIntent{}, false
				}
				return intents[0], true
			})
			if got, sends := awaitIntentSettled(t, rig.database, adopted.ID), listener.sendsUnder(adopted.DedupeID); len(sends) != 1 || got.State != model.IntentSent {
				t.Errorf("the message with connected_only that an older build left 30 hours ago: sends = %v, intent = %+v; want one send", sends, got)
			}
			got := awaitIntentSettled(t, rig.database, intents[3].ID)
			if sends := listener.sendsUnder(intents[3].DedupeID); len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
				t.Errorf("the ordinary message 30 hours old: sends = %v, intent = %+v; want one stored send", sends, got)
			}
			for index, name := range []string{"the message with connected_only", "the typed model switch", "the typed thinking switch"} {
				got := awaitIntentSettled(t, rig.database, intents[index].ID)
				sends, attempt := listener.sendsUnder(intents[index].DedupeID), messageAttempt(t, rig.database, posts[index], 1)
				if len(sends) != 0 || got.State != model.IntentFailed || got.LastError == nil ||
					attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != *got.LastError {
					t.Errorf("%s 30 hours old: sends = %v, intent = %+v, attempt = %+v; want no send and both failed with one reason",
						name, sends, got, attempt)
					continue
				}
				if hours, named := boundHours(*got.LastError); !strings.Contains(*got.LastError, "not sent") || !named || hours != 24 {
					t.Errorf("%s failed with %q, want it not sent within 24 hours", name, *got.LastError)
				}
			}
		})
	}
}

var boundHoursPattern = regexp.MustCompile(`\b(\d+) hours\b`)

func boundHours(failure string) (hours int, named bool) {
	match := boundHoursPattern.FindStringSubmatch(failure)
	if match == nil {
		return 0, false
	}
	hours, err := strconv.Atoi(match[1])
	return hours, err == nil
}
