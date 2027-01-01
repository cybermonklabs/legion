//go:build testhooks

package delivery_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheRoleLimitLeavesOtherSendsAlone(t *testing.T) {
	t.Parallel()
	const session, role = "s-outage", "reviewer"
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		session: {title: "outage", capabilities: []string{"steer"}, answer: readAsBeforeOutage},
	}, map[string]string{role: session})
	rig := newIntentRig(t, "LIM", listener, nil, testserver.TestServerOptions{})
	relay := api.ServerBackgroundForTest(rig.served).RelayIntent

	mention := func(target string) func(*testing.T, string) string {
		return func(t *testing.T, body string) string {
			id, _ := rig.Mention(t, body, target)
			return id
		}
	}
	message := func(target string) func(*testing.T, string) string {
		return func(t *testing.T, body string) string { return rig.issueMessage(t, body, target) }
	}
	broadcast := func(t *testing.T, body string) string {
		sent := apitest.PostBroadcast(t, rig.handler, map[string]any{"body": body, "delivery": "steer", "session_ids": []string{session}}, "alice")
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
		{name: "a mention of a role, tried", write: mention("role:" + role), tried: true, waits: true},
		{name: "a message to a role, tried", write: message("role:" + role), tried: true, waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			post, sends := row.write(t, t.Name()), 0
			if row.tried {
				outcome, err := relay(t.Context(), testserver.IntentOfPost(t, rig.database, post), nil, model.Fence{})
				if err != nil || !outcome.Retry {
					t.Fatalf("the first try answered %+v, %v; want it to be tried again", outcome, err)
				}
				sends++
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update delivery_intents
				set created_at = now() - interval '25 hours',
				    first_tried_at = case when first_tried_at is not null then now() - interval '23 hours' end,
				    next_attempt_at = null, last_error = null
				where post_id = $1
			`, post); err != nil {
				t.Fatalf("put the write 25 hours back and its first try two hours after it: %v", err)
			}
			intent := testserver.IntentOfPost(t, rig.database, post)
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
			if got := len(rig.listened.sendsOf(t.Name())); got != sends {
				t.Errorf("the listener took %d sends, want %d", got, sends)
			}
			if failure := core.DerefForTest(testserver.IntentOfPost(t, rig.database, post).LastError); !row.waits && !strings.Contains(failure, aDayAfterItsWrite) {
				t.Errorf("the post ended with %q, want it to say %q", failure, aDayAfterItsWrite)
			}
		})
	}
}
