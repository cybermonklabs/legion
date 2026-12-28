package outbox

import (
	"context"
	"errors"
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

// Each path must settle an expired intent without sending, including one a previous relay tried
// before losing its outcome. A fresh intent in the same scan or pass is the control that proves
// this listener and that path can actually send. The batch and the pass run separately so neither
// can conceal the other's result. The failure a person reads on the attempt names the hours of
// the bound the intent passed (model.DeliveryIntent.RetryDeadline): 24 for one first tried in its
// first day, and 72 for one whose bound is its window - one no relay tried, and one adopted 50
// hours after its attempt opened and first tried at its adoption, whose window, from its attempt's
// creation, ends before its first day does.
func TestExpiredIntentSettlesWithoutSendingOnBothOutboxPaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"event batch", "intent pass"} {
		for _, prior := range []struct {
			name              string
			tried             bool
			lastError         any
			committed, opened int
			hours             int
		}{
			{name: "never tried", committed: 73, hours: 72},
			{name: "tried without a recorded answer", tried: true, committed: 73, hours: 24},
			{name: "tried with a recorded failure", tried: true, lastError: "service starting", committed: 73},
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
				fresh := requireCommittedIntents(t, rig.database, freshPost, 1)[0]
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update delivery_intents
					set created_at = now() - make_interval(hours => $4),
					    first_tried_at = case when $2 then now() - make_interval(hours => $4) else null end,
					    last_error = $3
					where id = $1
				`, expired.ID, prior.tried, prior.lastError, prior.committed); err != nil {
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
				if !prior.tried && !strings.Contains(*got.LastError, "not sent") {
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

// A relay that prepared an intent must check the clock again after its turn opens. Waiting for the
// turn is no try, so an intent whose turn opens after its first day is first tried then, and its
// bound is its window (model.DeliveryIntent.RetryDeadline). A turn held past that window settles it
// failed with no send, and the failure a person reads names those 72 hours. A message meant only for
// a session running now ends at its first day all the same, and its failure names those 24.
func TestIntentRechecksExpiryAfterWaitingForItsTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		held          time.Duration
		connectedOnly bool
		hours         int // the bound its failure names, 0 for a send
	}{
		{name: "inside its first day"},
		{name: "held across its first day", held: model.IntentMaxRetryAge + time.Hour},
		{name: "held past its window", held: model.IntentSendWindow + time.Hour, hours: 72},
		{name: "for a running session, held across its first day", held: model.IntentMaxRetryAge + time.Hour, connectedOnly: true, hours: 24},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "s-turn-boundary"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			clock := clocktest.Held()
			rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
			var post string
			attemptOf := func() deliveryAttempt { return commentAttempt(t, rig.database, post, "session:"+session, 1) }
			receiptsOf := func() int { return commentReceipts(t, rig.database, post, "session:"+session, 1) }
			if row.connectedOnly {
				post = createdID(t, "the message for a running session", dispatchAs(t, rig.handler, http.MethodPost,
					"/api/v1/agents/"+session+"/messages",
					map[string]any{"body": "Only if you are running now.", "delivery": "steer", "connected_only": true}))
				attemptOf = func() deliveryAttempt { return messageAttempt(t, rig.database, post, 1) }
				receiptsOf = func() int { return messageReceipts(t, rig.database, post, 1) }
			} else {
				post = rig.mention(t, "A mention waiting for its turn.", nil, "session:"+session)
			}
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
			waitFor(t, "the relay to prepare the send while its turn is held", func() bool {
				attempt := attemptOf()
				return attempt.claimedAt != nil && attempt.sessionID != nil && *attempt.sessionID == session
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
			if row.hours != 0 {
				if len(sends) != 0 || got.State != model.IntentFailed || got.FirstTriedAt != nil {
					t.Fatalf("past the boundary sends = %v, intent = %+v; want no send, failed and never tried", sends, got)
				}
				if got.LastError == nil {
					t.Fatalf("the failed intent records no failure, want one that names its bound, %d hours", row.hours)
				}
				if hours, named := boundHours(*got.LastError); !strings.Contains(*got.LastError, "not sent") || !named || hours != row.hours {
					t.Fatalf("the failure reads %q, want it not sent within its bound, %d hours", *got.LastError, row.hours)
				}
			} else if len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
				t.Fatalf("inside the boundary sends = %v, intent = %+v; want one stored send", sends, got)
			}
			if receipts := receiptsOf(); receipts != 1 {
				t.Fatalf("the attempt has %d receipts, want one", receipts)
			}
		})
	}
}

// A send begun inside its intent's first day and answered after it counts its bound from that
// first try, so a failure that is otherwise tried again settles there.
func TestASendAnsweredAfterItsFirstDayIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	const session = "s-answered-late"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	clock := clocktest.Held()
	rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
	intent := requireCommittedIntents(t, rig.database, rig.mention(t, "A mention answered late.", nil, "session:"+session), 1)[0]
	release := listener.hold(t, intent.DedupeID)
	type relayed struct {
		outcome model.IntentOutcome
		err     error
	}
	result := make(chan relayed, 1)
	go func() {
		outcome, err := rig.relay(t.Context(), intent, nil, model.Fence{})
		result <- relayed{outcome, err}
	}()
	waitFor(t, "the listener to hold the mention's send", func() bool { return len(listener.sendsUnder(intent.DedupeID)) == 1 })
	clock.StepWall(model.IntentMaxRetryAge + time.Hour)
	release()
	answer := testwait.Receive(t, "the relay after the listener answers", result)
	got := intentByID(t, rig.database, intent.ID)
	if answer.err != nil || !answer.outcome.Settled || answer.outcome.Retry || got.State != model.IntentFailed {
		t.Fatalf("the relay answered %+v, %v and left %+v; want the intent failed without another try", answer.outcome, answer.err, got)
	}
}

// Only a try starts the 24 hours of an intent, and a failed look-up of its receiver is one. An
// intent that a relay claimed and gave back before its turn is still untried a day later, and is
// sent.
func TestOnlyATryStartsAnIntentsFirstDay(t *testing.T) {
	t.Parallel()
	const role, holder = "first-day-reviewer", "s-first-day"
	for _, row := range []struct {
		name   string
		lookUp bool
	}{
		{name: "a failed look-up", lookUp: true},
		{name: "a stopped turn"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStandInListener(t, map[string]string{holder: answersStored}, map[string]string{role: holder})
			rig := newRelayRig(t, listener)
			post := rig.mention(t, "A mention of the reviewer.", nil, "role:"+role)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			var turn *model.SendTurn
			if row.lookUp {
				listener.failRoleLookup(role)
			} else {
				before := model.NewSendTurn(nil)
				before.Release(false)
				turn = model.NewSendTurn(before)
			}
			outcome, err := rig.relay(t.Context(), intent, turn, model.Fence{})
			tried := intentByID(t, rig.database, intent.ID)
			if tried.State != model.IntentPending || len(listener.allSends()) != 0 || (tried.FirstTriedAt != nil) != row.lookUp ||
				outcome.Retry != row.lookUp || errors.Is(err, model.ErrSendTurnStopped) == row.lookUp {
				t.Fatalf("the relay answered %+v, %v and left %+v, sends %v; want it pending and unsent, a first try only from the look-up",
					outcome, err, tried, listener.allSends())
			}

			ageIntent(t, rig.database, intent.ID, model.IntentMaxRetryAge+time.Hour)
			dueIntent(t, rig.database, intent.ID)
			if _, err := rig.database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`, *intent.EventID); err != nil {
				t.Fatalf("publish the mention's event for the intent pass: %v", err)
			}
			if _, failed, fenced, _ := holding(t, rig.deps(t)).relayDueIntents(context.Background(), unfenced{}, false); failed || fenced {
				t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
			}

			got := intentByID(t, rig.database, intent.ID)
			sends := listener.sendsUnder(intent.DedupeID)
			if row.lookUp {
				if got.State != model.IntentFailed || got.AttemptCount != 1 || len(sends) != 0 {
					t.Fatalf("a day after its failed look-up the intent reads %+v, sends %v; want it failed without another try", got, sends)
				}
				return
			}
			if got.State != model.IntentSent || len(sends) != 1 {
				t.Fatalf("a day after its stopped turn the intent reads %+v, sends %v; want it sent once", got, sends)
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
	if receipts := messageReceipts(t, rig.database, expiredPost, 1); receipts != 1 {
		t.Fatalf("the expired message has %d failed receipts, want one", receipts)
	}
}

// A message meant only for a session running now - one that asks for it with connected_only, or a
// typed model or thinking switch, which carries no mark - is not sent once a day has passed since
// its write, though no relay tried it: it settles failed, naming those 24 hours. An ordinary
// message as old beside them is still inside its window and is sent.
func TestAMessageForARunningSessionIsNotSentAfterItsFirstDay(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"event batch", "intent pass"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			const markedSession, switchSession, ordinarySession = "s-marked", "s-switch", "s-ordinary"
			listener := newStandInListener(t, map[string]string{
				markedSession: answersStored, switchSession: answersStored, ordinarySession: answersStored,
			}, nil)
			rig := newRelayRig(t, listener)
			marked := createdID(t, "the message for a running session", dispatchAs(t, rig.handler, http.MethodPost,
				"/api/v1/agents/"+markedSession+"/messages",
				map[string]any{"body": "Only if you are running now.", "delivery": "steer", "connected_only": true}))
			typed := rig.directMessage(t, switchSession, "/model claude-opus")
			ordinary := rig.directMessage(t, ordinarySession, "An ordinary message.")
			posts := []string{marked, typed, ordinary}
			intents := make([]model.DeliveryIntent, len(posts))
			for index, post := range posts {
				intents[index] = requireCommittedIntents(t, rig.database, post, 1)[0]
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update delivery_intents set created_at = now() - interval '30 hours' where id = $1
				`, intents[index].ID); err != nil {
					t.Fatalf("age message %s's intent: %v", post, err)
				}
				if path == "intent pass" {
					if _, err := rig.database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`,
						eventOfPost(t, rig.database, "message.created", post)); err != nil {
						t.Fatalf("publish message %s's event for the intent pass: %v", post, err)
					}
				}
			}
			t.Cleanup(runOn(t, New(rig.deps(t))))

			got := awaitIntentSettled(t, rig.database, intents[2].ID)
			if sends := listener.sendsUnder(intents[2].DedupeID); len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
				t.Errorf("the ordinary message 30 hours old: sends = %v, intent = %+v; want one stored send", sends, got)
			}
			for index, name := range []string{"the message with connected_only", "the typed model switch"} {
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
