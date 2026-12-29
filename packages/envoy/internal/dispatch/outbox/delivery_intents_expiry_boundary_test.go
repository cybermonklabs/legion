package outbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each path settles an expired routine intent or a previously tried deliberate intent without
// sending. A fresh deliberate intent in the same scan or pass proves that the listener can
// actually send.
func TestExpiredIntentSettlesWithoutSendingOnBothOutboxPaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"event batch", "intent pass"} {
		for _, prior := range []struct {
			name      string
			tried     bool
			count     int
			lastError any
		}{
			{name: "routine never tried"},
			{name: "tried without a recorded answer", tried: true},
			{name: "tried with a recorded failure", tried: true, lastError: "service starting"},
			{name: "older writer counted a retry", count: 3, lastError: "service starting"},
		} {
			t.Run(path+"/"+prior.name, func(t *testing.T) {
				t.Parallel()
				const expiredSession, freshSession = "s-expired", "s-fresh"
				listener := newStandInListener(t, map[string]string{expiredSession: answersStored, freshSession: answersStored}, nil)
				rig := newRelayRig(t, listener)
				expiredPost := rig.mention(t, "The expired mention.", nil, "session:"+expiredSession)
				freshPost := rig.mention(t, "The fresh mention.", nil, "session:"+freshSession)
				expired := requireCommittedIntents(t, rig.database, expiredPost, 1)[0]
				if !prior.tried && prior.count == 0 {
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
					set created_at = now() - interval '73 hours',
					    first_tried_at = case when $2 then now() - interval '73 hours' else null end,
					    last_error = $3, attempt_count = $4
					where id = $1
				`, expired.ID, prior.tried, prior.lastError, prior.count); err != nil {
					t.Fatalf("age the expired intent: %v", err)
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
				if path == "event batch" {
					if end := box.scan(context.Background(), unfenced{}); end.failed || end.fenced || end.natsLost {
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
				if receipts := commentReceipts(t, rig.database, expiredPost, "session:"+expiredSession, 1); receipts != 1 {
					t.Fatalf("the expired attempt has %d receipts, want one", receipts)
				}
			})
		}
	}
}

// A deliberate attempt whose send turn was held past its commit-age bound can still make its
// first send. The companion arm releases the same turn inside the bound.
func TestUntriedDeliberateIntentCanSendAfterWaitingForItsTurn(t *testing.T) {
	t.Parallel()
	for _, crosses := range []bool{false, true} {
		t.Run(fmt.Sprintf("crosses boundary: %v", crosses), func(t *testing.T) {
			t.Parallel()
			const session = "s-turn-boundary"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			clock := clocktest.Held()
			rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
			post := rig.mention(t, "A mention waiting for its turn.", nil, "session:"+session)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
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
			if crosses {
				clock.StepWall(25 * time.Hour)
			}
			before.Release(true)
			answer := testwait.Receive(t, "the relay after its turn opens", result)
			if answer.err != nil || !answer.outcome.Settled {
				t.Fatalf("relay outcome = %+v, %v; want settled", answer.outcome, answer.err)
			}
			sends := listener.sendsUnder(intent.DedupeID)
			got := intentByID(t, rig.database, intent.ID)
			if len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
				t.Fatalf("after releasing the turn, sends = %v, intent = %+v; want one stored first send", sends, got)
			}
			if receipts := commentReceipts(t, rig.database, post, "session:"+session, 1); receipts != 1 {
				t.Fatalf("the attempt has %d receipts, want one", receipts)
			}
		})
	}
}

// A message whose send landed but whose settlement lost the hold must not be sent again after
// expiry. A fresh message proves the intent pass and listener are active in the same run.
func TestExpiredPreviouslyTriedMessageSettlesWithoutAnotherSend(t *testing.T) {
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
	if got.State != model.IntentFailed || got.LastError == nil ||
		!strings.Contains(*got.LastError, "may already have been delivered") ||
		attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != *got.LastError ||
		attempt.sessionID == nil || *attempt.sessionID != expiredSession {
		t.Fatalf("expired intent = %+v, attempt = %+v; want the prior recipient and the same uncertain failure", got, attempt)
	}
	var receipts int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from events
		where type = 'message.delivery' and payload->>'message_id' = $1 and payload->>'attempt' = '1'
		  and payload->>'state' = 'failed'
	`, expiredPost).Scan(&receipts); err != nil {
		t.Fatalf("count the message's failed receipts: %v", err)
	}
	if receipts != 1 {
		t.Fatalf("the expired message has %d failed receipts, want one", receipts)
	}
}
