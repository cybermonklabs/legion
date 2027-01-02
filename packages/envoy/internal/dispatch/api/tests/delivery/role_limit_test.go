//go:build testhooks

package delivery_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheRoleLimitLeavesOtherSendsAlone(t *testing.T) {
	t.Parallel()
	const session, role = "s-outage", "reviewer"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Title: "outage", Capabilities: []string{"steer"}, Answer: apitest.ReadAsBeforeOutage},
	}, map[string]string{role: session})
	rig := testserver.NewIntentRig(t, "LIM", listener, nil, testserver.TestServerOptions{})
	relay := api.ServerBackgroundForTest(rig.Served).RelayIntent

	mention := func(target string) func(*testing.T, string) string {
		return func(t *testing.T, body string) string {
			id, _ := rig.Mention(t, body, target)
			return id
		}
	}
	message := func(target string) func(*testing.T, string) string {
		return func(t *testing.T, body string) string { return rig.IssueMessage(t, body, target) }
	}
	carried := func(t *testing.T, body string) string {
		post := rig.IssueMessage(t, body, "role:"+role)
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			update delivery_intents set post_kind = 'message', reason = 'direct', dedupe_id = post_id::text || ':' || delivery
			where post_id = $1
		`, post); err != nil {
			t.Fatalf("give the message the intent of an older build: %v", err)
		}
		return post
	}
	broadcast := func(t *testing.T, body string) string {
		sent := apitest.PostBroadcast(t, rig.Handler, map[string]any{"body": body, "delivery": "steer", "session_ids": []string{session}}, "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("broadcast: status=%d body=%s", sent.Code, sent.Body.String())
		}
		return apitest.DecodeBody[apitest.BroadcastResponse](t, sent).Recipients[0].Message.ID
	}
	const day, aDayAfterItsWrite = 24 * time.Hour, "within 24 hours of its write"
	for _, row := range []struct {
		name  string
		write func(t *testing.T, body string) string
		tried bool
		waits bool
	}{
		{name: "a mention of a session", write: mention("session:" + session), tried: true},
		{name: "a message to a session", write: message("session:" + session), tried: true},
		{name: "a broadcast", write: broadcast, tried: true},
		{name: "a mention of a role, never tried", write: mention("role:" + role), waits: true},
		{name: "a message to a role, never tried", write: message("role:" + role), waits: true},
		{name: "an older build's message to a role, never tried", write: carried, waits: true},
		{name: "a mention of a role, tried", write: mention("role:" + role), tried: true, waits: true},
		{name: "a message to a role, tried", write: message("role:" + role), tried: true, waits: true},
		{name: "an older build's message to a role, tried", write: carried, tried: true, waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			post, sends := row.write(t, t.Name()), 0
			if row.tried {
				outcome, err := relay(t.Context(), testserver.IntentOfPost(t, rig.Database, post), nil, model.Fence{})
				if err != nil || !outcome.Retry {
					t.Fatalf("the first try answered %+v, %v; want it to be tried again", outcome, err)
				}
				sends++
			}
			if _, err := rig.Database.Pool.Exec(t.Context(), `
				update delivery_intents
				set created_at = now() - interval '25 hours',
				    first_tried_at = case when first_tried_at is not null then now() - interval '23 hours' end,
				    next_attempt_at = null, last_error = null
				where post_id = $1
			`, post); err != nil {
				t.Fatalf("put the write 25 hours back and its first try two hours after it: %v", err)
			}
			intent := testserver.IntentOfPost(t, rig.Database, post)
			want := intent.CreatedAt.Add(day)
			if row.waits {
				want = intent.CreatedAt.Add(3 * day)
				if row.tried {
					want = intent.FirstTriedAt.Add(model.RoleMaxTryAge)
				}
				sends++
			}
			if deadline := intent.RetryDeadline(time.Time{}, time.Now()); !deadline.Equal(want) {
				t.Errorf("the relay stops at %v, want %v", deadline, want)
			}
			outcome, err := relay(t.Context(), intent, nil, model.Fence{})
			if err != nil || outcome.Retry != row.waits || outcome.Settled == row.waits {
				t.Fatalf("a day after its write the relay answered %+v, %v; want it tried again: %t", outcome, err, row.waits)
			}
			if got := len(rig.Listened.SendsOf(t.Name())); got != sends {
				t.Errorf("the listener took %d sends, want %d", got, sends)
			}
			if failure := core.DerefForTest(testserver.IntentOfPost(t, rig.Database, post).LastError); !row.waits && !strings.Contains(failure, aDayAfterItsWrite) {
				t.Errorf("the post ended with %q, want it to say %q", failure, aDayAfterItsWrite)
			}
		})
	}
}
