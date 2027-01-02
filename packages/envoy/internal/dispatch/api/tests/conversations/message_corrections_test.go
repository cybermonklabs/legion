//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func messageBlockState(t *testing.T, database *store.Store, messageID string) (owed bool, sum string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from refs_forms_owed where kind = 'comment' and id = comment_id), coalesce(body_sha256, '') from comment_block_state where comment_id = $1
	`, messageID).Scan(&owed, &sum); err != nil {
		t.Fatalf("read the block state of %s: %v", messageID, err)
	}
	return owed, sum
}

func TestEditMessageIsAuthorOnlyAndOnlyOnAnIssue(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edit a message", "before")
	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the session's first body")

	person := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/messages/"+message.ID,
		map[string]any{"body": "a person's edit"}, "alice")
	requireNotAuthor(t, "a person edits a session's message", person, "message", "edit",
		"session session-0123456789abcdef", "person alice")
	other := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/messages/"+message.ID, map[string]any{
		"body": "another session's edit", "actor": map[string]any{"kind": "session", "id": "session-fedcba9876543210"},
	})
	requireNotAuthor(t, "another session edits it", other, "message", "edit",
		"session session-0123456789abcdef", "session session-fedcba9876543210")

	edited := apitest.EditIssueMessage(t, handler, message.ID, "the session's second body", "")
	if edited.Body != "the session's second body" || edited.EditedAt == nil {
		t.Fatalf("the author's edit answered %#v, want the new body and edited_at", edited)
	}

	own := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "the person's first body"}, "alice")
	if theirs := apitest.EditIssueMessage(t, handler, own.ID, "the person's second body", "alice"); theirs.Body != "the person's second body" {
		t.Fatalf("the person's edit answered %#v, want their new body", theirs)
	}

	conversation := apitest.SeedConversationMessage(t, database,
		model.Actor{Kind: "user", ID: "alice"}, "a message of a conversation", "session:s1")
	for _, refused := range []struct {
		who      string
		response *httptest.ResponseRecorder
	}{
		{"a session that is not its author", apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+conversation, map[string]any{
			"body": "an edit of another author's message", "actor": apitest.SessionActor(),
		})},
		{"its author", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+conversation,
			map[string]any{"body": "an edit of a conversation message"}, "alice")},
	} {
		if refused.response.Code != http.StatusConflict || !strings.Contains(refused.response.Body.String(), `"code":"NOT_AN_ISSUE_MESSAGE"`) ||
			strings.Contains(refused.response.Body.String(), "a message of a conversation") {
			t.Fatalf("%s edits a conversation message: status=%d body=%s, want 409 NOT_AN_ISSUE_MESSAGE with no text of the post",
				refused.who, refused.response.Code, refused.response.Body.String())
		}
	}
	var held string
	if err := database.Pool.QueryRow(context.Background(),
		`select body from comments where id = $1`, conversation).Scan(&held); err != nil {
		t.Fatalf("read the conversation message: %v", err)
	}
	if held != "a message of a conversation" {
		t.Fatalf("the conversation message after the refused edits = %q, want it untouched", held)
	}
}

func TestDeleteMessageIsAuthorOnlyAndOnlyOnAnIssueAndFinal(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete a message", "before")
	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the withdrawn claim")

	person := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+message.ID, nil, "alice")
	requireNotAuthor(t, "a person deletes a session's message", person, "message", "delete",
		"session session-0123456789abcdef", "person alice")
	other := apitest.SessionRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+message.ID, map[string]any{
		"actor": map[string]any{"kind": "session", "id": "session-fedcba9876543210"},
	})
	requireNotAuthor(t, "another session deletes it", other, "message", "delete",
		"session session-0123456789abcdef", "session session-fedcba9876543210")

	conversation := apitest.SeedConversationMessage(t, database,
		model.Actor{Kind: "user", ID: "alice"}, "a message of a conversation", "session:s1")
	refused := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+conversation, nil, "alice")
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"NOT_AN_ISSUE_MESSAGE"`) {
		t.Fatalf("the author deletes a conversation message: status=%d body=%s, want 409 NOT_AN_ISSUE_MESSAGE",
			refused.Code, refused.Body.String())
	}

	deleted := apitest.DeleteIssueMessage(t, handler, message.ID, "")
	if deleted.Body != "" || deleted.DeletedAt == nil || deleted.DeletedBy == nil || deleted.DeletedBy.ID != "session-0123456789abcdef" {
		t.Fatalf("the delete answered %#v, want an empty body with the mark", deleted)
	}
	again := apitest.SessionRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+message.ID, map[string]any{
		"actor": apitest.SessionActor(),
	})
	if again.Code != http.StatusConflict || !strings.Contains(again.Body.String(), `"code":"POST_DELETED"`) {
		t.Fatalf("a second delete: status=%d body=%s, want 409 POST_DELETED", again.Code, again.Body.String())
	}
}

func TestEditMessageReadsBackTheNewBodyAndTheTimeOfTheEdit(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An edited message reads", "before")
	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the first body")
	if message.EditedAt != nil {
		t.Fatalf("a message nobody edited carries edited_at %v", message.EditedAt)
	}

	edited := apitest.EditIssueMessage(t, handler, message.ID, "the corrected body", "")

	read := testserver.ReadMessageThread(t, handler, message.ID)
	if read.Message.Body != "the corrected body" {
		t.Fatalf("the message reads %q, want the corrected body", read.Message.Body)
	}
	if read.Message.EditedAt == nil || !read.Message.EditedAt.Equal(*edited.EditedAt) {
		t.Fatalf("the message reads edited_at %v, want the time the edit answered, %v", read.Message.EditedAt, edited.EditedAt)
	}
	if read.Message.EditedAt.Before(read.Message.CreatedAt) {
		t.Fatalf("edited_at %s is before created_at %s", read.Message.EditedAt, read.Message.CreatedAt)
	}

	events := apitest.IssueEventsOfType(t, handler, issue.Key, "comment.edited")
	if len(events) != 1 {
		t.Fatalf("the issue holds %d comment.edited events, want the one the edit appended", len(events))
	}
	var payload struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatalf("decode the comment.edited payload: %v", err)
	}
	if payload.ID != message.ID || payload.Body != "the corrected body" {
		t.Fatalf("the comment.edited payload = %#v, want the message with its new body", payload)
	}

	history := testserver.ReadPostHistory(t, handler, "/api/v2/messages/"+message.ID+"/corrections")
	if len(history.Entries) != 1 || history.Entries[0].Body != "the first body" {
		t.Fatalf("the message's history = %#v, want the one body the edit replaced", history.Entries)
	}
}

func TestMessageBlockIndexFollowsAnEditAndADelete(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An edited message's blocks", "before")
	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key,
		"The first paragraph of the claim.\n\nThe second paragraph of it.")
	if blocks := commentBlockRows(t, database, message.ID); len(blocks) != 2 {
		t.Fatalf("the message indexed %d blocks, want the body's two", len(blocks))
	}

	apitest.EditIssueMessage(t, handler, message.ID, "The one paragraph that replaces both.", "")

	if owed, _ := messageBlockState(t, database, message.ID); owed {
		t.Fatalf("the message is still owed a block index after its edit")
	}
	current := 0
	for _, block := range commentBlockRows(t, database, message.ID) {
		if !block.current {
			continue
		}
		current++
		if block.excerpt != "The one paragraph that replaces both." {
			t.Fatalf("the block in the edited body reads %q, want the new text", block.excerpt)
		}
	}
	if current != 1 {
		t.Fatalf("the edited body holds %d blocks, want the one it splits into", current)
	}

	apitest.WindowOwedItems(t, database)
	if windows := apitest.PostEmbeddingWindows(t, database, "comment/"+message.ID); windows == 0 {
		t.Fatalf("the message holds no embedding window before the delete, so dropping them proves nothing")
	}

	apitest.DeleteIssueMessage(t, handler, message.ID, "")

	if owed, _ := messageBlockState(t, database, message.ID); owed {
		t.Fatalf("the message is still owed a block index after its delete")
	}
	for index, block := range commentBlockRows(t, database, message.ID) {
		if block.current {
			t.Fatalf("block %d is still in the body after the delete", index)
		}
		if block.excerpt != "" {
			t.Fatalf("block %d keeps the excerpt %q, which a reply read would serve as its text", index, block.excerpt)
		}
	}
	if events := apitest.IssueEventsOfType(t, handler, issue.Key, "comment.deleted"); len(events) != 1 {
		t.Fatalf("the issue holds %d comment.deleted events, want the one the delete appended", len(events))
	}
	apitest.WindowOwedItems(t, database)
	if windows := apitest.PostEmbeddingWindows(t, database, "comment/"+message.ID); windows != 0 {
		t.Fatalf("the deleted message keeps %d embedding windows, want none: a meaning search would reach it", windows)
	}
}

func TestOwedBlocksOfAnEditedMessageAreStampedAtTheEdit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Owed blocks of an edit", "before")
	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the first body")
	apitest.EditIssueMessage(t, handler, message.ID, "the corrected body", "")

	apitest.ForgetCommentParts(t, database, message.ID)
	apitest.OweItemIndex(t, database, refs.ItemComment, message.ID)

	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(), "body": "answering that block", "in_reply_to": message.ID, "in_reply_to_block": "b1",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply naming a block of the message: status=%d body=%s", reply.Code, reply.Body.String())
	}

	var changedAt, createdAt, editedAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select e.at, c.created_at, c.edited_at
		from text_editions e join comments c on c.id = e.comment_id
		where e.comment_id = $1 and e.words_in = 'item' and e.part_changed = array[e.number]
	`, message.ID).Scan(&changedAt, &createdAt, &editedAt); err != nil {
		t.Fatalf("read the re-indexed block: %v", err)
	}
	if !changedAt.Equal(editedAt) {
		t.Fatalf("the block changed at %s, want the time of the edit %s (created_at is %s)", changedAt, editedAt, createdAt)
	}
}

// TestAReplyToABlockOfAnOpenCommentBuildsItsEditionsFirst: a save of the release before left the comment in table_copy_open
// and without its index. The reply's plan builds the editions from the old tables, in the turn that the reply has.
func TestAReplyToABlockOfAnOpenCommentBuildsItsEditionsFirst(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reply to an open comment", "before")
	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the words of the block")
	for _, statement := range []string{
		`with no_copy as (select set_config('dispatch.copy_mirrors', 'on', true) as set)
			delete from text_editions e using no_copy where no_copy.set = 'on' and e.comment_id = $1`,
		`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', $1, 'to_build', 'revision')`,
	} {
		apitest.SeedExec(t, database, "open the comment "+message.ID, statement, message.ID)
	}
	apitest.OweItemIndex(t, database, refs.ItemComment, message.ID)

	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(), "body": "answering that block", "in_reply_to": message.ID, "in_reply_to_block": "b1",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply naming a block of the message: status=%d body=%s", reply.Code, reply.Body.String())
	}
	var editions, open int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from text_editions where comment_id::text = $1 and words_in = 'item' and number = 1 and part_ids = '{b1}'),
		       (select count(*) from table_copy_open where id = $1)`, message.ID).Scan(&editions, &open); err != nil {
		t.Fatalf("read the editions of the answered message: %v", err)
	}
	if editions != 1 || open != 0 {
		t.Fatalf("the answered message has %d first editions with its one part and %d open texts, want 1 and 0", editions, open)
	}
}
