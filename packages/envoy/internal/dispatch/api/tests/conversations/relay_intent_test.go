//go:build testhooks

package conversations_test

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestARelayAnswerSaysWhetherItsListenerSendWasMade(t *testing.T) {
	t.Parallel()
	relayed := func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
		return relay(context.Background(), intent, model.NewSendTurn(nil), model.Fence{})
	}
	cancelledOnceAnswered := func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		return relay(ctx, intent, model.NewSendTurn(nil), model.Fence{FenceHooks: model.FenceHooks{OnAnswered: cancel}})
	}
	cancelled := func(_ model.IntentOutcome, err error) bool { return errors.Is(err, context.Canceled) }
	retried := func(outcome model.IntentOutcome, err error) bool { return err == nil && outcome.Retry }
	settledSent := func(outcome model.IntentOutcome, err error) bool {
		return err == nil && outcome.Settled && outcome.State == model.IntentSent
	}
	for _, row := range []struct {
		name     string
		target   string
		takeover time.Duration
		spoil    string
		relay    func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error)
		answered func(model.IntentOutcome, error) bool
		wants    string
		noSend   bool
		tried    bool
	}{
		{
			name:   "its first read fails before its turn",
			target: "ghost",
			relay: func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return relay(ctx, intent, model.NewSendTurn(nil), model.Fence{})
			},
			answered: cancelled,
			wants:    "context.Canceled",
			noSend:   true,
		},
		{
			name:     "its target resolves to no live session and its write fails after its turn",
			target:   "ghost",
			relay:    cancelledOnceAnswered,
			answered: cancelled,
			wants:    "context.Canceled",
			noSend:   true,
			tried:    true,
		},
		{
			name:     "its target resolves to no live session and it records its retry",
			target:   "ghost",
			takeover: apitest.PastTheRun,
			relay:    relayed,
			answered: retried,
			wants:    "a retry",
			noSend:   true,
			tried:    true,
		},
		{
			name:   "its attempt cannot be read past its bound and it ends with no receipt",
			target: "s2",
			spoil:  `update message_deliveries set requested_by = '5' where message_id = $1`,
			relay: func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
				intent.PastBound = true
				return relayed(relay, intent)
			},
			answered: func(outcome model.IntentOutcome, err error) bool {
				return err == nil && outcome.Settled && outcome.State == model.IntentFailed
			},
			wants:  "the intent settled failed",
			noSend: true,
		},
		{
			name:     "its write fails once a live session's listener answered its send",
			target:   "s2",
			relay:    cancelledOnceAnswered,
			answered: cancelled,
			wants:    "context.Canceled",
			tried:    true,
		},
		{
			name:     "a live session's listener took its send and answered nothing, and it records its retry",
			target:   "dropping",
			relay:    relayed,
			answered: retried,
			wants:    "a retry",
			tried:    true,
		},
		{
			name:     "it settles once a live session's listener answered its send",
			target:   "s2",
			relay:    relayed,
			answered: settledSent,
			wants:    "the intent settled sent",
			tried:    true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.StoppedAndLive(t)
			listener.AddSession("dropping", apitest.FakeSession{Title: "dropping", Capabilities: []string{"steer"}, DropsSends: true})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.Url, Clock: clocktest.Held(), TakeoverWindow: cmp.Or(row.takeover, shortTakeoverWindow),
			})
			message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, row.target, map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			intents, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("message %s's pending delivery intents = %+v (%v), want one", message.ID, intents, err)
			}
			if row.spoil != "" {
				if _, err := database.Pool.Exec(context.Background(), row.spoil, message.ID); err != nil {
					t.Fatalf("leave a value that no build decodes: %v", err)
				}
			}
			outcome, err := row.relay(api.ServerBackgroundForTest(served).RelayIntent, intents[0])
			if !row.answered(outcome, err) {
				t.Fatalf("the relay answered %+v, %v; want %s", outcome, err, row.wants)
			}
			if marked := errors.Is(err, model.ErrRelayUnsent) || outcome.Unsent; marked != row.noSend {
				t.Fatalf("the relay answered %+v, %v, saying it made no send: %t; want %t", outcome, err, marked, row.noSend)
			}
			wantSends := 1
			if row.noSend {
				wantSends = 0
			}
			if sends := listener.SentTo(row.target); len(sends) != wantSends {
				t.Fatalf("the listener took %d sends for %s, want %d", len(sends), row.target, wantSends)
			}
			if kept := testserver.IntentOfPost(t, database, message.ID).FirstTriedAt; (kept != nil) != row.tried {
				t.Fatalf("the relay answered %+v, %v, leaving the first try %v; want one kept: %t", outcome, err, kept, row.tried)
			}
		})
	}
}

func TestATriedIntentWhoseAttemptRowIsGoneEndsRefused(t *testing.T) {
	t.Parallel()
	const session = "dropping"
	for _, row := range []struct {
		name, remove string
		post         func(t *testing.T, handler http.Handler) string
	}{
		{
			name:   "a message",
			remove: `delete from message_deliveries where message_id = $1`,
			post: func(t *testing.T, handler http.Handler) string {
				return requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, session, map[string]any{
					"body": "Can you pick up the deploy?", "delivery": "steer",
				}, "alice")).ID
			},
		},
		{
			name:   "a comment",
			remove: `delete from comment_deliveries where comment_id = $1`,
			post: func(t *testing.T, handler http.Handler) string {
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A mention whose attempt is gone", "before")
				return apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
					"body": "Can you pick up the deploy?", "mentions": []map[string]any{{"target": "session:" + session}},
				})).ID
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
				session: {Title: "deployer", Capabilities: []string{"steer"}, DropsSends: true},
			})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.Url, Clock: clocktest.Held(), TakeoverWindow: shortTakeoverWindow,
			})
			post := row.post(t, handler)
			if err := testserver.RelayOnce(t, served, database, post); err != nil {
				t.Fatalf("the relay's first try: %v", err)
			}
			if removed, err := database.Pool.Exec(t.Context(), row.remove, post); err != nil || removed.RowsAffected() != 1 {
				t.Fatalf("remove the attempt's row: %v, %v; want one row removed", removed, err)
			}
			intent := testserver.IntentOfPost(t, database, post)
			if intent.State != model.IntentPending || intent.FirstTriedAt == nil {
				t.Fatalf("the intent after its first try = %+v, want it pending with that try kept", intent)
			}
			want := model.IntentOutcome{Settled: true, State: model.IntentRefused, Unsent: true}
			if outcome, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intent, nil, model.Fence{}); err != nil || outcome != want {
				t.Fatalf("the relay of a tried intent whose attempt row is gone answered %+v, %v; want %+v", outcome, err, want)
			}
			if ended := testserver.IntentOfPost(t, database, post); ended.State != model.IntentRefused {
				t.Fatalf("the tried intent whose attempt row is gone = %+v, want it refused", ended)
			}
			if sends := listener.SentTo(session); len(sends) != 1 {
				t.Fatalf("the listener took %d sends, want the first try's one", len(sends))
			}
		})
	}
}
