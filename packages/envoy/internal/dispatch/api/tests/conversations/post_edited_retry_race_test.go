//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A person's Retry reads the post before it takes the owner's lock, and an edit of the post takes
// that lock too. This row holds the lock while the Retry waits on it, edits the post as the edit
// route writes its row under the same lock, and lets the Retry through. The Retry must then send
// the text the edit wrote, in the frame and in the body beside it alike: both are built from the
// comment as the relay reads it under the attempt's claim (commentRelay.prepare,
// mentionFrameEvent). A frame built from what was read before the lock - the comment.created
// event a comment's frame replays - carries the text the edit replaced. A message is its comment,
// so the message row's edit writes that comment as the mention row's does.
// holdWriterBehindOwnerLock is the race of the route table, as in post_deleted_retry_race_test.go.
func TestARetryQueuedBehindAnEditSendsTheEditedText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite
	}{
		{name: "the mention retry route", ready: readyRetryOfAnEditedMention},
		{name: "the message retry route", ready: readyRetryOfAnEditedMessage},
	} {
		t.Run(row.name, func(t *testing.T) {
			apitest.HoldWriterBehindOwnerLock(t, row.name, row.ready(t, testserver.RouteFixture{}))
		})
	}
}

const editedText = "The corrected text the Retry must send."

func sentTheEditedText(t *testing.T, frames func() []apitest.ListenedFrame) {
	t.Helper()
	taken := testwait.Until(t, "the Retry's frame at the listener (the frames taken)", func() ([]apitest.ListenedFrame, bool) {
		taken := frames()
		return taken, len(taken) >= 2
	})
	if len(taken) != 2 {
		t.Fatalf("the listener took %d sends, want the post's first and the Retry's", len(taken))
	}
	if retried := taken[1]; retried.Message != editedText || retried.EventBody != editedText {
		t.Fatalf("the Retry sent %q beside a frame carrying %q, want the edited text %q in both",
			retried.Message, retried.EventBody, editedText)
	}
}

func readyRetryOfAnEditedMention(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	listener, frames := apitest.RecordingSessionListener(t, "steer")
	base.Options.Relay = true
	return testserver.MentionRetryWrite(t, base, listener.URL, "The mention whose text an edit replaces.",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || apitest.DecodeBody[apitest.CommentDeliveryRead](t, answer).Attempt != 2 {
				t.Fatalf("retry the edited mention: status=%d body=%s, want 201 and attempt 2", answer.Code, answer.Body.String())
			}
			sentTheEditedText(t, frames)
		},
		func(t *testing.T, holder pgx.Tx, _ testserver.ItemRowFixture, commentID string) {
			t.Helper()
			if _, err := holder.Exec(t.Context(), `update comments set body = $2, edited_at = now() where id = $1`,
				commentID, editedText); err != nil {
				t.Fatalf("edit the comment while the Retry waits: %v", err)
			}
		})
}

func readyRetryOfAnEditedMessage(t *testing.T, base testserver.RouteFixture) apitest.LockedItemWrite {
	t.Helper()
	listener, frames := apitest.RecordingSessionListener(t, "btw")
	return testserver.MessageRetryWrite(t, base, listener.URL, "The message whose text an edit replaces.",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || apitest.DecodeBody[model.MessageDelivery](t, answer).Attempt != 2 {
				t.Fatalf("retry the edited message: status=%d body=%s, want 201 and attempt 2", answer.Code, answer.Body.String())
			}
			sentTheEditedText(t, frames)
		},
		func(t *testing.T, holder pgx.Tx, _ testserver.ItemRowFixture, messageID string) {
			t.Helper()
			if _, err := holder.Exec(t.Context(), `update comments set body = $2, edited_at = now() where id = $1`,
				messageID, editedText); err != nil {
				t.Fatalf("edit the message's comment while the Retry waits: %v", err)
			}
		})
}
