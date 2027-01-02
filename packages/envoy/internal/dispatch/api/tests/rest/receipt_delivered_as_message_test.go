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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Where the listener answers a send as a repeat of one that the session has, as the real one does for a key that it
// knows, the receipt says duplicate, and the session holds the post once. A build that ended between a send and its
// record leaves such a repeat, also one of a build before messages became comments.
func TestTheReceiptOfARepeatedSendSaysDuplicate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener, sends := apitest.NewMentionListener(t)
	sends.DropRepeats()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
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
			insert into delivery_intents (`+storetest.DeliveryIntentColumns+`)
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
		frame := "s1 " + pending(t, post).DedupeID
		sends.Mu.Lock()
		defer sends.Mu.Unlock()
		sends.Delivered[frame] = struct{}{}
	}
	taken := func(t *testing.T, post string) int {
		t.Helper()
		count := 0
		for _, send := range sends.Sent() {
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
		landed, release := sends.HoldAnswer("s1")
		defer release()
		tryCtx, kill := context.WithCancel(ctx)
		defer kill()
		ended := make(chan struct{})
		intent := pending(t, post)
		go func() {
			defer close(ended)
			_, _ = api.ServerBackgroundForTest(served).RelayIntent(tryCtx, intent, nil, model.Fence{})
		}()
		testwait.Receive(t, "release 1's first send to reach the listener", landed)
		kill()
		testwait.Receive(t, "release 1's first try to end", ended)
	}

	for _, row := range []struct {
		name      string
		post      func(t *testing.T) string
		sent      func(t *testing.T, post string)
		duplicate bool
		taken     int
	}{
		{"a message the base sent", func(t *testing.T) string { return carried(t, model.IntentPostMessage) }, sentByTheBase, true, 0},
		{"a broadcast copy the base sent", func(t *testing.T) string { return carried(t, model.IntentPostBroadcast) }, sentByTheBase, true, 0},
		{"a mention the base sent", mention, sentByTheBase, true, 0},
		{"a message nobody sent", func(t *testing.T) string { return carried(t, model.IntentPostMessage) }, func(*testing.T, string) {}, false, 1},
		{"a message release 1 sent and did not settle", func(t *testing.T) string { return carried(t, model.IntentPostMessage) }, sentAndNotSettled, true, 1},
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
			if written.Duplicate != row.duplicate || written.State != model.DeliveryStateSent {
				t.Errorf("the receipt is %s, want state sent and duplicate %t", payloads[0], row.duplicate)
			}
			if got := taken(t, post); got != row.taken {
				t.Errorf("the session took %d of release 1's sends, want %d", got, row.taken)
			}
		})
	}
}
