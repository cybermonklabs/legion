//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A delete of a post settles each pending attempt this build sends of it and leaves pending each
// one the later release's rows name, which that release settles. Each post is a message of this
// build to s1 with the later release's mirror of it as a comment, and a pending pair on each side
// (mirroredPendingPair): message attempt 1 and comment attempt 2 are this build's, and comment
// attempt 1 and message attempt 2 the later release's, each named by the other side's intent.
//
// DELETE /api/v2/comments/{id} answers comment attempt 1 pending and comment attempt 2 failed with
// the delete's cause, and DELETE /api/v2/messages/{id} message attempt 1 failed with that cause and
// message attempt 2 pending. Each leaves its rows as it answers them, appends one delivery
// receipt, the failed attempt's, with that cause, and leaves the later release's attempt, its
// claim included, and the intent that names it as they were. A post the later release carried,
// with no comment.created, whose every pending attempt is that release's (laterRetriedCarriedPost):
// a delete of it as a comment or as a message leaves each of them and each intent as they were, and
// appends no receipt.
func TestADeleteSettlesOnlyThisBuildsPendingAttempts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "DELPAIR", "Deletes beside a later release")
	s1, cause := "s1", endedByThePostsDelete

	t.Run("comment", func(t *testing.T) {
		comment := testserver.SweepRig{T: t, Database: database}.MirroredPendingPair(issue)
		answer := deleteBesideTheLaterRelease[model.Comment](t, handler, database, "/api/v2/comments/", comment,
			`select 'comment attempt 1', coalesce(string_agg(to_jsonb(d)::text, E'\n'), '') from comment_deliveries d
			 where d.comment_id = any($1::uuid[]) and d.attempt = 1`,
			`select 'its message intent', coalesce(string_agg(to_jsonb(i)::text, E'\n'), '') from delivery_intents i
			 where i.post_id = any($1::uuid[]) and i.post_kind = 'message' and i.attempt = 1`)
		if got, want := attemptsJSON(t, answer.Deliveries), attemptsJSON(t, []model.CommentDelivery{
			{CommentID: comment, Target: "session:s1", Attempt: 1, Delivery: "steer", SessionID: &s1, State: "pending"},
			{CommentID: comment, Target: "session:s1", Attempt: 2, Delivery: "aside", SessionID: &s1, State: "failed", Error: &cause},
		}); got != want {
			t.Errorf("the delete answered the comment's attempts\n%s\nwant\n%s", got, want)
		}
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state || coalesce(' ' || error, ''), ', ' order by target, attempt)
			from comment_deliveries where comment_id = $1
		`, comment).Scan(&attempts); err != nil {
			t.Fatalf("read the comment's attempts: %v", err)
		}
		if want := "1 pending, 2 failed " + cause; attempts != want {
			t.Errorf("after the delete the comment's attempts read %q, want %q", attempts, want)
		}
		var receipt model.CommentDeliveryEventPayload
		onlyDeliveryReceipt(t, database, comment, "comment.delivery", &receipt)
		if got, want := apitest.AsJSON(t, receipt), apitest.AsJSON(t, model.CommentDeliveryEventPayload{
			CommentID: comment, Target: "session:s1", Attempt: 2, Delivery: "aside", SessionID: &s1, State: "failed", Error: cause,
		}); got != want {
			t.Errorf("the delete's comment.delivery receipt is\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("message", func(t *testing.T) {
		message := testserver.SweepRig{T: t, Database: database}.MirroredPendingPair(issue)
		rig := testserver.SweepRig{T: t, Database: database}
		rig.Exec(`
			insert into comment_mentions (comment_id, target, delivery)
			values ($1, 'session:s2', 'btw')
		`, message)
		rig.Exec(`
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
			values ($1, 'session:s2', 1, 'btw', 's2', 'pending', now() - interval '5 minutes', now() - interval '5 minutes')
		`, message)
		rig.Exec(`
			insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id)
			values ('comment', $1, 'session:s2', 1, 'issue:' || $2, 's2', 'mention', 'btw', $3)
		`, message, issue, model.CommentMentionIdempotencyKey(message, "session:s2", "btw", 1))
		answer := deleteBesideTheLaterRelease[model.Message](t, handler, database, "/api/v2/messages/", message,
			`select 'message attempt 2', coalesce(string_agg(to_jsonb(d)::text, E'\n'), '') from message_deliveries d
			 where d.message_id = any($1::uuid[]) and d.attempt = 2`,
			`select 'its comment intents', coalesce(string_agg(to_jsonb(i)::text, E'\n' order by i.target, i.attempt), '') from delivery_intents i
			 where i.post_id = any($1::uuid[]) and i.post_kind = 'comment'`,
			`select 'the other target attempt', coalesce(string_agg(to_jsonb(d)::text, E'\n'), '') from comment_deliveries d
			 where d.comment_id = any($1::uuid[]) and d.target = 'session:s2'`)
		alice := &model.Actor{Kind: "user", ID: "alice"}
		if got, want := attemptsJSON(t, answer.Deliveries), attemptsJSON(t, []model.MessageDelivery{
			{MessageID: message, Attempt: 1, Delivery: "steer", SessionID: "s1", State: "failed", Error: &cause, RequestedBy: alice},
			{MessageID: message, Attempt: 2, Delivery: "aside", SessionID: "s1", State: "pending", RequestedBy: alice},
		}); got != want {
			t.Errorf("the delete answered the message's attempts\n%s\nwant\n%s", got, want)
		}
		var attempts string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(attempt || ' ' || state || coalesce(' ' || error, ''), ', ' order by attempt)
			from message_deliveries where message_id = $1
		`, message).Scan(&attempts); err != nil {
			t.Fatalf("read the message's attempts: %v", err)
		}
		if want := "1 failed " + cause + ", 2 pending"; attempts != want {
			t.Errorf("after the delete the message's attempts read %q, want %q", attempts, want)
		}
		var receipt model.MessageDeliveryEventPayload
		onlyDeliveryReceipt(t, database, message, "message.delivery", &receipt)
		if got, want := apitest.AsJSON(t, receipt), apitest.AsJSON(t, model.MessageDeliveryEventPayload{
			MessageID: message, Attempt: 1, Delivery: "steer", SessionID: "s1", Target: "session:s1", State: "failed", Error: cause,
		}); got != want {
			t.Errorf("the delete's message.delivery receipt is\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("carried", func(t *testing.T) {
		rig := testserver.SweepRig{T: t, Database: database}
		for _, route := range []string{"/api/v2/comments/", "/api/v2/messages/"} {
			post := rig.LaterRetriedCarriedPost(issue, "10 minutes", "aside")
			deleteBesideTheLaterRelease[json.RawMessage](t, handler, database, route, post,
				`select 'its attempts', coalesce(string_agg(row::text, E'\n' order by row::text), '') from (
					select to_jsonb(c) as row from comment_deliveries c where c.comment_id = any($1::uuid[])
					union all
					select to_jsonb(m) from message_deliveries m where m.message_id = any($1::uuid[])) attempts`,
				`select 'its intents', coalesce(string_agg(to_jsonb(i)::text, E'\n' order by i.post_kind, i.attempt), '')
				 from delivery_intents i where i.post_id = any($1::uuid[])`)
			if receipts := deliveryReceipts(t, database, post); len(receipts) != 0 {
				t.Errorf("DELETE %s%s of a post the later release carried appended the delivery receipts %+v, want none", route, post, receipts)
			}
		}
	})
}

func deleteBesideTheLaterRelease[T any](
	t *testing.T, handler http.Handler, database *store.Store, route, post string, laterRows ...string,
) T {
	t.Helper()
	before := storetest.LaterReleaseRows(t, database, []string{post}, laterRows...)
	deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, route+post, nil, "alice")
	if deleted.Code != http.StatusOK {
		t.Fatalf("DELETE %s%s: status=%d body=%s, want 200", route, post, deleted.Code, deleted.Body.String())
	}
	if after := storetest.LaterReleaseRows(t, database, []string{post}, laterRows...); !maps.Equal(after, before) {
		t.Errorf("DELETE %s%s changed the later release's attempt or the intent that names it:\n%s",
			route, post, storetest.LaterReleaseDiff(before, after))
	}
	return apitest.DecodeBody[T](t, deleted)
}

func onlyDeliveryReceipt(t *testing.T, database *store.Store, post, eventType string, payload any) {
	t.Helper()
	receipts := deliveryReceipts(t, database, post)
	if len(receipts) != 1 || receipts[0].Type != eventType {
		t.Fatalf("the delete appended the delivery receipts %+v, want one %s", receipts, eventType)
	}
	if err := json.Unmarshal([]byte(receipts[0].Payload), payload); err != nil {
		t.Fatalf("decode the %s receipt: %v", eventType, err)
	}
}

func deliveryReceipts(t *testing.T, database *store.Store, post string) []struct{ Type, Payload string } {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, payload::text from events
		where type in ('comment.delivery', 'message.delivery')
		  and coalesce(payload ->> 'comment_id', payload ->> 'message_id') = $1
		order by id
	`, post)
	if err != nil {
		t.Fatalf("read the delivery receipts of %s: %v", post, err)
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Type, Payload string }])
	if err != nil {
		t.Fatalf("read the delivery receipts of %s: %v", post, err)
	}
	return receipts
}

func attemptsJSON(t *testing.T, attempts any) string {
	t.Helper()
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(apitest.AsJSON(t, attempts)), &rows); err != nil {
		t.Fatalf("decode the attempts %T: %v", attempts, err)
	}
	for _, row := range rows {
		delete(row, "created_at")
	}
	return apitest.AsJSON(t, rows)
}
