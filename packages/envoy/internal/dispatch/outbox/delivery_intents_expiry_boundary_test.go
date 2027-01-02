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
						update event_delivery_state set published_at = now()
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

// A relay that prepared an intent inside its window must check the clock again after its turn
// opens, against the bound the outbox reads. A wait for a turn is no try, so an intent whose turn
// opens after its first day still has its window (model.DeliveryIntent.RetryDeadline), and is
// sent. A turn held across the window settles it failed with no send, and the failure a person
// reads names those 72 hours.
func TestIntentRechecksExpiryAfterWaitingForItsTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		held  time.Duration
		fails bool
	}{
		{name: "inside its first day"},
		{name: "held across its first day", held: model.IntentMaxRetryAge + time.Hour},
		{name: "held past its window", held: model.IntentSendWindow + time.Hour, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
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
			clock.StepWall(row.held)
			before.Release(true)
			answer := testwait.Receive(t, "the relay after its turn opens", result)
			if answer.err != nil || !answer.outcome.Settled {
				t.Fatalf("relay outcome = %+v, %v; want settled", answer.outcome, answer.err)
			}
			sends := listener.sendsUnder(intent.DedupeID)
			got := intentByID(t, rig.database, intent.ID)
			if row.fails {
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
	outcome, err := rig.relay(t.Context(), expired, nil, holdLostAfterTheSend(listener, expired.DedupeID))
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
		update event_delivery_state set published_at = now() where id = any($1::bigint[])
	`, []int64{eventOfPost(t, rig.database, "comment.created", expiredPost), eventOfPost(t, rig.database, "comment.created", freshPost)}); err != nil {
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
	attempt := commentAttempt(t, rig.database, expiredPost, "session:"+expiredSession, 1)
	if got.State != model.IntentFailed || got.LastError == nil ||
		!strings.Contains(*got.LastError, "may already have been delivered") ||
		attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != *got.LastError ||
		attempt.sessionID == nil || *attempt.sessionID != expiredSession {
		t.Fatalf("expired intent = %+v, attempt = %+v; want the prior recipient and the same uncertain failure", got, attempt)
	}
	if receipts := commentReceiptsIn(t, rig.database, expiredPost, "session:"+expiredSession, 1, model.DeliveryStateFailed); receipts != 1 {
		t.Fatalf("the expired message has %d failed receipts, want one", receipts)
	}
}

// A post meant only for a session running now asks for it with connected_only, or is a typed /model
// or /effort to that session, which carries no mark. Where nobody tried it for more than 24 hours
// from its write, it settles failed, naming those hours, and is not sent; an hour short of them it
// is sent. An ordinary post an hour past them is still inside its window and is sent. So is an
// issue comment's mention, which has neither form: a comment with no connected_only to ask by, whose
// text is words, whatever it says. So is a message with connected_only whose attempt an older build
// left as long ago with no intent: its day counts from its adoption.
func TestAPostForARunningSessionIsNotSentAfterItsFirstDay(t *testing.T) {
	t.Parallel()
	direct := func(version, route, body string, connectedOnly bool) func(*testing.T, *relayRig, string) string {
		return func(t *testing.T, rig *relayRig, session string) string {
			t.Helper()
			return createdID(t, "the post "+body, dispatchAs(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/"+route,
				map[string]any{"body": body, "delivery": "steer", "connected_only": connectedOnly}))
		}
	}
	const marked, typedModel, typedEffort = "Only if you are running now.", "/model claude-opus", "/effort high"
	posts := []struct {
		name       string
		write      func(*testing.T, *relayRig, string) string
		forRunning bool
	}{
		{"a direct post with connected_only", direct("v2", "comments", marked, true), true},
		{"a direct post that types /model", direct("v2", "comments", typedModel, false), true},
		{"a direct post that types /effort", direct("v2", "comments", typedEffort, false), true},
		{"a post through the message route with connected_only", direct("v1", "messages", marked, true), true},
		{"a post through the message route that types /model", direct("v1", "messages", typedModel, false), true},
		{"an old message that types /model", func(t *testing.T, rig *relayRig, session string) string {
			return rig.baseDirectMessage(t, session, typedModel)
		}, true},
		{"an ordinary direct post", direct("v2", "comments", "An ordinary post.", false), false},
		{"an issue comment's mention that reads /model", func(t *testing.T, rig *relayRig, session string) string {
			return rig.mention(t, typedModel, nil, "session:"+session)
		}, false},
	}
	for _, path := range []string{"event batch", "intent pass"} {
		for _, hours := range []int{23, 25} {
			t.Run(fmt.Sprintf("%s, %d hours after the write", path, hours), func(t *testing.T) {
				t.Parallel()
				session := func(index int) string { return fmt.Sprintf("s-running-%d", index) }
				const leftSession = "s-left"
				answers := map[string]string{leftSession: answersStored}
				for index := range posts {
					answers[session(index)] = answersStored
				}
				listener := newStandInListener(t, answers, nil)
				rig := newRelayRig(t, listener)
				intents := make([]model.DeliveryIntent, len(posts))
				for index, post := range posts {
					intents[index] = requireCommittedIntents(t, rig.database, post.write(t, rig, session(index)), 1)[0]
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update delivery_intents set created_at = now() - make_interval(hours => $2) where id = $1
					`, intents[index].ID, hours); err != nil {
						t.Fatalf("date the intent of %s: %v", post.name, err)
					}
					if path == "intent pass" {
						if _, err := rig.database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now() where id = $1`,
							*intents[index].EventID); err != nil {
							t.Fatalf("publish the event of %s for the intent pass: %v", post.name, err)
						}
					}
				}
				left := rig.baseDirectMessage(t, leftSession, marked)
				execOne(t, rig, "take away the intent that an older build does not write", `delete from delivery_intents where post_id = $1`, left)
				execOne(t, rig, "mark and age the attempt that an older build left", `
					update comment_deliveries set connected_only = 'connected_only',
					       created_at = now() - make_interval(hours => $2), claimed_at = now() - make_interval(hours => $2)
					where comment_id = $1
				`, left, hours)
				t.Cleanup(runOn(t, New(rig.deps(t))))

				adopted := testwait.Until(t, "the outbox to adopt the attempt that an older build left", func() (model.DeliveryIntent, bool) {
					intents := intentsOfPost(t, rig.database, left)
					if len(intents) == 0 {
						return model.DeliveryIntent{}, false
					}
					return intents[0], true
				})
				if got, sends := awaitIntentSettled(t, rig.database, adopted.ID), listener.sendsUnder(adopted.DedupeID); !adopted.ConnectedOnly ||
					len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
					t.Errorf("the message with connected_only that an older build left: sends = %v, adopted %+v, settled %+v; want one stored send",
						sends, adopted, got)
				}
				for index, post := range posts {
					got := awaitIntentSettled(t, rig.database, intents[index].ID)
					sends, attempt := listener.sendsUnder(got.DedupeID), commentAttempt(t, rig.database, got.PostID, got.Target, 1)
					if !post.forRunning || hours < 24 {
						if len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent || attempt.state != model.DeliveryStateSent {
							t.Errorf("%s: sends = %v, intent = %+v, attempt = %+v; want one stored send", post.name, sends, got, attempt)
						}
						continue
					}
					if len(sends) != 0 || got.State != model.IntentFailed || got.LastError == nil ||
						attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != *got.LastError {
						t.Errorf("%s: sends = %v, intent = %+v, attempt = %+v; want no send and both failed with one reason",
							post.name, sends, got, attempt)
						continue
					}
					if bound, named := boundHours(*got.LastError); !strings.Contains(*got.LastError, "not sent") || !named || bound != 24 {
						t.Errorf("%s failed with %q, want it not sent within 24 hours", post.name, *got.LastError)
					}
				}
			})
		}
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
