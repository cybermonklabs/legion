//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAPostThatTheRoleServiceEndedSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer rolesend.Answer
		want   string
	}{
		{"refused", rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"},
			"Dispatch did not deliver POST to the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"Envoy already holds another message under its id (`key_taken`). " +
				"To deliver it, find the session that should hold this role, and send it the work again."},
		{"stored, and no read was recorded", rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "expired"},
			"No read of POST by the role `ROLE` was recorded. It was first tried at FIRST, and Dispatch stopped at STOPPED: " +
				"no session confirmed it in time (`expired`). " + rolesend.MayHaveArrivedAdvice},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				rig.sender.tell(row.answer)
				requireRelayed(t, rig.server, post.ID)
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if intent.SettledAt == nil || intent.FirstTriedAt == nil {
					t.Fatalf("the intent is %+v, want it tried and ended", intent)
				}
				const minute = "2006-01-02 15:04 UTC"
				want := rig.issue + ": " + strings.NewReplacer(
					"POST", "the "+kind+" dispatch://"+rig.issue+"/"+kind+"/"+post.ID, "ROLE", servedRole,
					"FIRST", intent.FirstTriedAt.UTC().Format(minute), "STOPPED", intent.SettledAt.UTC().Format(minute),
				).Replace(row.want)
				if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 1 || comments[0] != want {
					t.Errorf("the undelivered comments are\n%q, want one\n%q", comments, want)
				}
			})
		}
	}
}

func TestARoleServiceRefusalWritesNoCommentWhileALaterReleaseSendsANewerAttempt(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, kind)
			var newer string
			readNewer := func() string {
				t.Helper()
				table, id := "comment_deliveries", "comment_id"
				if kind == listenerwire.DispatchPostMessage {
					table, id = "message_deliveries", "message_id"
				}
				var rows string
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select to_jsonb(d)::text || (
						select jsonb_agg(i order by i.post_kind)::text from delivery_intents i
						where i.post_id = $1 and i.attempt = 2
					) from `+table+` d where d.`+id+` = $1 and d.attempt = 2
				`, post.ID).Scan(&rows); err != nil {
					t.Fatalf("read the later release's newer attempt: %v", err)
				}
				return rows
			}
			rig.sender.during = func(rolesend.Request) {
				attempt := `insert into comment_deliveries (comment_id, target, attempt, delivery, state)
					values ($1, $2, 2, 'steer', 'pending')`
				if kind == listenerwire.DispatchPostMessage {
					attempt = `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
						values ($1, 2, 'steer', 's-release1-holder', 'pending')`
				}
				target := "role:" + servedRole
				args := []any{post.ID, target}
				if kind == listenerwire.DispatchPostMessage {
					args = args[:1]
				}
				if _, err := rig.database.Pool.Exec(t.Context(), attempt, args...); err != nil {
					t.Fatalf("write the later release's newer attempt: %v", err)
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `
					insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
					select kind, $1, $2, 2, $3, 'mention', 'steer', $4
					from unnest(array['comment', 'message']) kind
				`, post.ID, target, servedRole, post.ID+":release1:2"); err != nil {
					t.Fatalf("record the later release's ownership of the newer attempt: %v", err)
				}
				newer = readNewer()
			}
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
			requireRelayed(t, rig.server, post.ID)
			if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateFailed {
				t.Errorf("the refused attempt is %+v, want it failed", got)
			}
			if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
				t.Errorf("the refusal wrote the undelivered comments %q while release 1 sends attempt 2", comments)
			}
			if newer == "" || readNewer() != newer {
				t.Error("the later release's newer attempt or its intents changed")
			}
			if requests := rig.sender.requests(); len(requests) != 1 {
				t.Errorf("the role service took %d requests, want only attempt 1", len(requests))
			}
		})
	}
}
