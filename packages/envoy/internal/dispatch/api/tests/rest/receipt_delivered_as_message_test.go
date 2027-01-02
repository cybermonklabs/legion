//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestReleaseOneMarksADuplicateOfABaseMessageSendOnItsReceipt: where release 1's first send of a
// message's or a broadcast copy's intent is answered as a duplicate, the stream holds only the
// base's message frame of the post, and release 1's receipt says so (delivered_as_message). The
// receipt of a mention whose send the base made first, of a first send that repeats none, and of
// release 1's second try after a first whose answer it never read carry no such mark. The stream
// answers a repeated key as the real one does, and every receipt is the one release 1's relay
// writes. Each send of release 1 is a comment's frame, the repeat of a message of the base too, and
// goes out under the base's key, so the session holds the post once.
func TestReleaseOneMarksADuplicateOfABaseMessageSendOnItsReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener := apitest.NewMentionListener(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Envoy: listener.Envoy, Clock: clocktest.Held()})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Receipts of repeated sends", "before")

	const target = "session:s1"
	carried := func(t *testing.T, kind string) string {
		t.Helper()
		var post string
		if err := database.Pool.QueryRow(ctx, `
			with sent as (
				insert into broadcasts (author, body, delivery)
				select '{"kind":"user","id":"alice"}', 'A base message.', 'steer' where $1 = 'broadcast'
				returning id
			)
			insert into comments (direct_session_id, author, body, broadcast_id, broadcast_position, moved)
			values ('s1', '{"kind":"user","id":"alice"}', 'A base message.', (select id from sent), (select 0 from sent), true)
			returning id::text`, kind).Scan(&post); err != nil {
			t.Fatalf("write the base's message: %v", err)
		}
		apitest.SeedExec(t, database, "the base's mention", `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, $2, 'steer', 's1')`, post, target)
		apitest.SeedExec(t, database, "the base's pending attempt", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by, queues_unknown_session)
			values ($1, $2, 1, 'steer', 's1', 'pending', '{"kind":"user","id":"alice"}', true)`, post, target)
		apitest.SeedExec(t, database, "the base's intent", `
			insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
			values ($2, $1::uuid, $3, 1, null, 'agent:s1', 0, 's1', 'direct', 'steer', false, $1::uuid::text || ':steer', now())`, post, kind, target)
		return post
	}
	mention := func(t *testing.T) string {
		t.Helper()
		return apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body": "A mention the base sent.", "mentions": []map[string]any{{"target": target}},
		})).ID
	}
	pending := func(t *testing.T, post string) model.DeliveryIntent {
		t.Helper()
		intents, err := testserver.ReadDeliveryIntents(ctx, database.Pool, `post_id = $1::uuid and state = 'pending'`, post)
		if err != nil || len(intents) != 1 {
			t.Fatalf("the pending intents of %s are %+v (%v), want one", post, intents, err)
		}
		return intents[0]
	}
	sentByTheBase := func(t *testing.T, post string) {
		t.Helper()
		apitest.SeedExec(t, database, "the base's first try, whose answer it never read", `
			update delivery_intents set first_tried_at = now() where post_id = $1::uuid`, post)
		sent, err := listener.Direct().Send(ctx, envoy.SendInput{
			TargetSession: "s1", Message: "A base message.", Payload: json.RawMessage(`{}`), IdempotencyKey: pending(t, post).DedupeID,
		})
		if err != nil || sent.Duplicate {
			t.Fatalf("the base's send of %s answers %+v, %v, want it stored as the first under its key", post, sent, err)
		}
	}
	taken := func(t *testing.T, post string) int {
		t.Helper()
		count := 0
		for _, send := range listener.Sends() {
			var frame struct {
				Event struct {
					Type    string `json:"type"`
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
			}
			if err := json.Unmarshal([]byte(send.Payload), &frame); err != nil {
				t.Fatalf("decode the frame %s: %v", send.Payload, err)
			}
			if frame.Event.Payload.ID != post {
				continue
			}
			if frame.Event.Type != "comment.created" {
				t.Errorf("release 1 sent the post in a %s frame, want comment.created", frame.Event.Type)
			}
			if !send.Duplicate {
				count++
			}
		}
		return count
	}
	sentAndNotSettled := func(t *testing.T, post string) {
		t.Helper()
		landed, release := listener.HoldAnswer("s1")
		defer release()
		tryCtx, kill := context.WithCancel(ctx)
		defer kill()
		ended := make(chan struct{})
		intent := pending(t, post)
		go func() {
			defer close(ended)
			_, _ = api.ServerBackgroundForTest(served).RelayIntent(tryCtx, intent, nil, model.Fence{})
		}()
		testwait.Receive(t, "release 1's first send to land", landed)
		kill()
		testwait.Receive(t, "release 1's first try to end", ended)
	}

	type receipt struct{ duplicate, deliveredAsMessage bool }
	for _, row := range []struct {
		name  string
		post  func(t *testing.T) string
		sent  func(t *testing.T, post string)
		want  receipt
		taken int
	}{
		{"a message the base sent", func(t *testing.T) string { return carried(t, model.IntentPostMessage) }, sentByTheBase, receipt{true, true}, 0},
		{"a broadcast copy the base sent", func(t *testing.T) string { return carried(t, model.IntentPostBroadcast) }, sentByTheBase, receipt{true, true}, 0},
		{"a mention the base sent", mention, sentByTheBase, receipt{true, false}, 0},
		{"a message nobody sent", func(t *testing.T) string { return carried(t, model.IntentPostMessage) }, func(*testing.T, string) {}, receipt{false, false}, 1},
		{"a message release 1 sent and did not settle", func(t *testing.T) string { return carried(t, model.IntentPostMessage) }, sentAndNotSettled, receipt{true, false}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := row.post(t)
			row.sent(t, post)
			if outcome, err := api.ServerBackgroundForTest(served).RelayIntent(ctx, pending(t, post), nil, model.Fence{}); err != nil || !outcome.Settled {
				t.Fatalf("release 1's relay of the intent answers %+v, %v, want it settled", outcome, err)
			}
			rows, err := database.Pool.Query(ctx, `select payload from events where type = 'comment.delivery' and payload->>'comment_id' = $1`, post)
			if err != nil {
				t.Fatalf("read the receipts of %s: %v", post, err)
			}
			payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if err != nil || len(payloads) != 1 {
				t.Fatalf("release 1 wrote the receipts %s (%v) of the post, want one", payloads, err)
			}
			var written model.CommentDeliveryEventPayload
			if err := json.Unmarshal(payloads[0], &written); err != nil {
				t.Fatalf("decode the receipt %s: %v", payloads[0], err)
			}
			if got := (receipt{written.Duplicate, written.DeliveredAsMessage}); got != row.want || written.State != model.DeliveryStateSent {
				t.Errorf("the receipt is %s, want state sent, duplicate %t and delivered_as_message %t", payloads[0], row.want.duplicate, row.want.deliveredAsMessage)
			}
			if got := taken(t, post); got != row.taken {
				t.Errorf("the session took %d of release 1's sends, want %d", got, row.taken)
			}
		})
	}
}
