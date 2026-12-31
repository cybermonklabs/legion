//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/conversationstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// R3 of dispatch://INFRA-1523: a delete is final, and a new delivery of a deleted post is refused
// 409 POST_DELETED, so no send carries the text the delete withdrew. A person's Retry reads the
// post before it takes the owner's lock; this row holds that lock while the Retry waits on it,
// deletes the post as the delete route writes it under the same lock, and lets the Retry through.
// The Retry must then read the post again under the lock and refuse, opening no attempt: a Retry
// judged on the post it read before the lock claims an attempt after the delete and sends the
// withdrawn body. holdWriterBehindOwnerLock is the race of the route table: the writer queues on
// the owner lock with nothing written, and the holder's meanwhile commits before the writer runs.
func TestARetryQueuedBehindADeleteOpensNoAttemptOfTheDeletedPost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite
	}{
		{name: "the mention retry route", ready: readyRetryOfADeletedMention},
		{name: "the message retry route", ready: readyRetryOfADeletedMessage},
	} {
		t.Run(row.name, func(t *testing.T) {
			apitest.HoldWriterBehindOwnerLock(t, row.name, row.ready(t, testserver.RouteFixture{}))
		})
	}
}

func readyRetryOfADeletedMention(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	listener := apitest.ItemRowSessionListener(t, "steer")
	base.Options.EnvoyURL = listener.URL
	fixture := base.Issue(t, "Mention retry behind a delete")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body":     "The withdrawn mention the Retry must not send again.",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.SettledCommentDeliveries(t, fixture.Database, comment.ID)
	write := fixture.RouteWrite(t, "the delivery attempt it claims",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			conversationstest.RefusedAsDeleted(t, "a mention Retry the delete beat to the owner lock", answer)
			if attempts := fixture.RowCount(t, `select count(*) from comment_deliveries where comment_id = $1`, comment.ID); attempts != 1 {
				t.Fatalf("the deleted mention holds %d attempts after the Retry, want its one first attempt", attempts)
			}
		})
	write.Meanwhile = func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		if _, err := holder.Exec(t.Context(), `
			update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb
			where id = $1
		`, comment.ID); err != nil {
			t.Fatalf("delete the comment while the Retry waits: %v", err)
		}
	}
	return write
}

func readyRetryOfADeletedMessage(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	listener := apitest.ItemRowSessionListener(t, "btw")
	base.Options.EnvoyURL, base.Options.Relay = listener.URL, true
	fixture := base.Issue(t, "Message retry behind a delete")
	message := apitest.CreateIssueMessage(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body": "The withdrawn message the Retry must not send again.", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("the message this row retries = %#v, want one attempt sent to the listener's session",
			message.Deliveries)
	}
	write := fixture.RouteWrite(t, "the delivery attempt it claims",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/messages/"+message.ID+"/deliveries",
				map[string]any{"delivery": "btw"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			conversationstest.RefusedAsDeleted(t, "a message Retry the delete beat to the owner lock", answer)
			if attempts := fixture.RowCount(t, `select count(*) from message_deliveries where message_id = $1`, message.ID); attempts != 1 {
				t.Fatalf("the deleted message holds %d attempts after the Retry, want its one first attempt", attempts)
			}
		})
	write.Meanwhile = func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		if _, err := holder.Exec(t.Context(), `
			update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb
			where id = $1
		`, message.ID); err != nil {
			t.Fatalf("delete the message while the Retry waits: %v", err)
		}
	}
	return write
}
