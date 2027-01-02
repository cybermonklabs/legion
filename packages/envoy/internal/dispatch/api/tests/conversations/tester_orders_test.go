//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func testerHoldIsFree(t *testing.T, database *store.Store, what string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `select 1 from duty_holds for update nowait`); err != nil {
		t.Errorf("%s waits and holds the right to send: %v", what, err)
	}
}

func TestTesterEachWriteWhoseAttemptAloneEnded(t *testing.T) {
	listener := apitest.StoppedAndLive(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, Clock: clocktest.Held()})
	conversations.TesterFence = testerOutbox(t, served).TesterFence()
	const end = `update comment_deliveries set state = 'sent', error = null where comment_id = $1`
	intentOf := func(tried bool) model.DeliveryIntent {
		post := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s2", map[string]any{
			"body": "Can you pick up the deploy?", "delivery": "steer",
		}, "alice")).ID
		if tried {
			return triedIntent(t, database, post)
		}
		return testserver.IntentOfPost(t, database, post)
	}
	wants := map[string]string{
		"the stamp of a try": model.IntentPending, "the end of an attempt and its intent": model.IntentSent,
		"the end of an attempt that cannot be read": model.IntentSent,
	}
	for index := range conversations.IntentWritesForTest(served.Server, model.DeliveryIntent{}) {
		tried := conversations.IntentWritesForTest(served.Server, model.DeliveryIntent{})[index].Name != "the stamp of a try"
		alone, waited, queued := intentOf(tried), intentOf(tried), intentOf(tried)
		write := conversations.IntentWritesForTest(served.Server, waited)[index]
		t.Run(write.Name, func(t *testing.T) {
			ctx := testwait.Context(t)
			apitest.SeedExec(t, database, "the end of the attempt alone", end, alone.PostID)
			if err := conversations.IntentWritesForTest(served.Server, alone)[index].Run(ctx); err != nil {
				t.Fatalf("with nobody beside it: %v", err)
			}
			holder := beginHolding(t, database, holdAttemptSQL, waited.PostID, waited.Target, waited.Attempt)
			answered := make(chan error, 1)
			go func() { answered <- write.Run(ctx) }()
			requireQueued(t, holder, write.Name, answered)
			if _, err := holder.Exec(ctx, end, waited.PostID); err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, write.Name, answered); err != nil {
				t.Fatalf("after its wait: %v", err)
			}
			want, got := testerState(t, database, alone), testerState(t, database, waited)
			t.Logf("TESTER attempt alone ended, %s\n  after  %s", write.Name, got)
			if got != want {
				t.Errorf("after the wait %s, and with nobody beside it %s", got, want)
			}
			if intent := wants[write.Name]; intent != "" {
				var state, tried string
				if err := database.Pool.QueryRow(ctx, `select state, coalesce(comment_relay_first_tried_at::text, '') from delivery_intents where id = $1`, waited.ID).Scan(&state, &tried); err != nil {
					t.Fatal(err)
				}
				if state != intent || intent == model.IntentPending && tried != "" {
					t.Errorf("the intent is %s, tried %q; want %s", state, tried, intent)
				}
			}
			row := beginHolding(t, database, `select 1 from delivery_intents where id = $1 for update`, queued.ID)
			go func() { answered <- conversations.IntentWritesForTest(served.Server, queued)[index].Run(ctx) }()
			requireQueued(t, row, write.Name+", at the row of the queue", answered)
			testerHoldIsFree(t, database, write.Name+", at the row of the queue")
			if _, err := database.Pool.Exec(ctx, `select 1 from comment_deliveries where comment_id = $1 for update nowait`, queued.PostID); err == nil {
				t.Errorf("%s waits at the row of the queue with the attempt free", write.Name)
			}
			if err := row.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, write.Name, answered); err != nil {
				t.Fatalf("after its wait at the row of the queue: %v", err)
			}
		})
	}
}

func TestTesterAKeptCopysEndWaitsBeforeTheRightToSend(t *testing.T) {
	listener := apitest.StoppedAndLive(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, Clock: clocktest.Held()})
	relay := testerOutbox(t, served)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A kept copy", "Spec").Key
	for _, recorded := range []bool{false, true} {
		name := map[bool]string{false: "the notice", true: "the recorded end"}[recorded]
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			post := requireCreatedMessage(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer", "target": "session:s2",
			}, "alice")).ID
			role, envelope := "kept-role", "kept-envelope-"+name
			apitest.SeedExec(t, database, "a copy of the post that Envoy keeps", `
				with mention as (insert into comment_mentions (comment_id, target, delivery) values ($1, 'role:' || $2, 'steer'))
				insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state)
				values ($1, 'role:' || $2, 1, 'steer', 's2', $3, 'sent')`, post, role, envelope)
			end := attempts.KeptCopy{PostID: post, Role: role, EnvelopeID: envelope}
			write := func() error {
				return relay.TesterNotice(ctx, listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: post}, envelope, role)
			}
			if recorded {
				apitest.SeedExec(t, database, "an end recorded before", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ($1, $2, $3, $4)`,
					end.EnvelopeID, end.Role, listenerwire.DispatchPostComment, end.PostID)
				write = func() error { return relay.TesterRecorded(ctx, end) }
			}
			holder := beginHolding(t, database, holdAttemptSQL, post, "role:"+role, 1)
			answered := make(chan error, 1)
			go func() { answered <- write() }()
			testwait.UntilBeforeAnswer(t, "the end of the copy to give its locks back and wait for the held attempt", name, answered, func() (int, bool) {
				waiting := database.Pool.WritersInMemoryForTest()
				return waiting, waiting == 1
			})
			held := 0
			for range 300 {
				if _, err := database.Pool.Exec(ctx, `select 1 from duty_holds for update nowait`); err != nil {
					held++
				}
				time.Sleep(time.Millisecond)
			}
			t.Logf("TESTER %s: while it waits, the right to send was held in %d of 300 looks", name, held)
			if held != 0 {
				t.Errorf("%s waits and holds the right to send in %d of 300 looks", name, held)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, name, answered); err != nil {
				t.Fatalf("after its wait: %v", err)
			}
			var state string
			if err := database.Pool.QueryRow(ctx, `select state from comment_deliveries where comment_id = $1 and target = 'role:' || $2`, post, role).Scan(&state); err != nil || state != model.DeliveryStateFailed {
				t.Errorf("the kept copy is %s (%v), want %s", state, err, model.DeliveryStateFailed)
			}
		})
	}
}
