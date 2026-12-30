//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func createSessionIssueMessage(t *testing.T, handler http.Handler, issueKey, body string) model.Message {
	t.Helper()
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"actor": apitest.SessionActor(), "body": body,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[model.Message](t, created)
}

func messageBlockRows(t *testing.T, database *store.Store, messageID string) []commentBlockRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select position is not null, excerpt from message_blocks
		where message_id = $1 order by block_id
	`, messageID)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", messageID, err)
	}
	defer rows.Close()
	var blocks []commentBlockRow
	for rows.Next() {
		var block commentBlockRow
		if err := rows.Scan(&block.current, &block.excerpt); err != nil {
			t.Fatalf("scan a block of %s: %v", messageID, err)
		}
		blocks = append(blocks, block)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of %s: %v", messageID, err)
	}
	return blocks
}

func messageBlockState(t *testing.T, database *store.Store, messageID string) (owed bool, sum string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select owed_at is not null, coalesce(body_sha256, '') from message_block_state where message_id = $1
	`, messageID).Scan(&owed, &sum); err != nil {
		t.Fatalf("read the block state of %s: %v", messageID, err)
	}
	return owed, sum
}

func TestEditMessageIsAuthorOnlyAndOnlyOnAnIssue(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edit a message", "before")
	message := createSessionIssueMessage(t, handler, issue.Key, "the session's first body")

	person := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+message.ID,
		map[string]any{"body": "a person's edit"}, "alice")
	requireNotAuthor(t, "a person edits a session's message", person, "message", "edit",
		"session session-0123456789abcdef", "person alice")
	other := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+message.ID, map[string]any{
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
	stranger := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+conversation, map[string]any{
		"body": "an edit of another author's message", "actor": apitest.SessionActor(),
	})
	requireNotAuthor(t, "a session edits a person's conversation message", stranger, "message", "edit",
		"person alice", "session session-0123456789abcdef")
	refused := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+conversation,
		map[string]any{"body": "an edit of a conversation message"}, "alice")
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"NOT_AN_ISSUE_MESSAGE"`) {
		t.Fatalf("the author edits a conversation message: status=%d body=%s, want 409 NOT_AN_ISSUE_MESSAGE",
			refused.Code, refused.Body.String())
	}
	var held string
	if err := database.Pool.QueryRow(context.Background(),
		`select body from messages where id = $1`, conversation).Scan(&held); err != nil {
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
	message := createSessionIssueMessage(t, handler, issue.Key, "the withdrawn claim")

	person := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+message.ID, nil, "alice")
	requireNotAuthor(t, "a person deletes a session's message", person, "message", "delete",
		"session session-0123456789abcdef", "person alice")
	other := apitest.SessionRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+message.ID, map[string]any{
		"actor": map[string]any{"kind": "session", "id": "session-fedcba9876543210"},
	})
	requireNotAuthor(t, "another session deletes it", other, "message", "delete",
		"session session-0123456789abcdef", "session session-fedcba9876543210")

	conversation := apitest.SeedConversationMessage(t, database,
		model.Actor{Kind: "user", ID: "alice"}, "a message of a conversation", "session:s1")
	refused := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+conversation, nil, "alice")
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"NOT_AN_ISSUE_MESSAGE"`) {
		t.Fatalf("the author deletes a conversation message: status=%d body=%s, want 409 NOT_AN_ISSUE_MESSAGE",
			refused.Code, refused.Body.String())
	}

	deleted := apitest.DeleteIssueMessage(t, handler, message.ID, "")
	if deleted.Body != "" || deleted.DeletedAt == nil || deleted.DeletedBy == nil || deleted.DeletedBy.ID != "session-0123456789abcdef" {
		t.Fatalf("the delete answered %#v, want an empty body with the mark", deleted)
	}
	again := apitest.SessionRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+message.ID, map[string]any{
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
	message := createSessionIssueMessage(t, handler, issue.Key, "the first body")
	if message.EditedAt != nil {
		t.Fatalf("a message nobody edited carries edited_at %v", message.EditedAt)
	}

	edited := apitest.EditIssueMessage(t, handler, message.ID, "the corrected body", "")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+message.ID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the message: status=%d body=%s", response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[conversations.MessageReadForTest](t, response)
	if read.Message.Body != "the corrected body" {
		t.Fatalf("the message reads %q, want the corrected body", read.Message.Body)
	}
	if read.Message.EditedAt == nil || !read.Message.EditedAt.Equal(*edited.EditedAt) {
		t.Fatalf("the message reads edited_at %v, want the time the edit answered, %v", read.Message.EditedAt, edited.EditedAt)
	}
	if read.Message.EditedAt.Before(read.Message.CreatedAt) {
		t.Fatalf("edited_at %s is before created_at %s", read.Message.EditedAt, read.Message.CreatedAt)
	}

	events := apitest.IssueEventsOfType(t, handler, issue.Key, "message.edited")
	if len(events) != 1 {
		t.Fatalf("the issue holds %d message.edited events, want the one the edit appended", len(events))
	}
	var payload struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatalf("decode the message.edited payload: %v", err)
	}
	if payload.ID != message.ID || payload.Body != "the corrected body" {
		t.Fatalf("the message.edited payload = %#v, want the message with its new body", payload)
	}

	history := testserver.ReadPostHistory(t, handler, "/api/v1/messages/"+message.ID+"/history")
	if len(history.Entries) != 1 || history.Entries[0].Body != "the first body" {
		t.Fatalf("the message's history = %#v, want the one body the edit replaced", history.Entries)
	}
}

func TestMessageBlockIndexFollowsAnEditAndADelete(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An edited message's blocks", "before")
	message := createSessionIssueMessage(t, handler, issue.Key,
		"The first paragraph of the claim.\n\nThe second paragraph of it.")
	if blocks := messageBlockRows(t, database, message.ID); len(blocks) != 2 {
		t.Fatalf("the message indexed %d blocks, want the body's two", len(blocks))
	}

	apitest.EditIssueMessage(t, handler, message.ID, "The one paragraph that replaces both.", "")

	if owed, _ := messageBlockState(t, database, message.ID); owed {
		t.Fatalf("the message is still owed a block index after its edit")
	}
	current := 0
	for _, block := range messageBlockRows(t, database, message.ID) {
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
	if windows := apitest.PostEmbeddingWindows(t, database, "message/"+message.ID); windows == 0 {
		t.Fatalf("the message holds no embedding window before the delete, so dropping them proves nothing")
	}

	apitest.DeleteIssueMessage(t, handler, message.ID, "")

	if owed, _ := messageBlockState(t, database, message.ID); owed {
		t.Fatalf("the message is still owed a block index after its delete")
	}
	for index, block := range messageBlockRows(t, database, message.ID) {
		if block.current {
			t.Fatalf("block %d is still in the body after the delete", index)
		}
		if block.excerpt != "" {
			t.Fatalf("block %d keeps the excerpt %q, which a reply read would serve as its text", index, block.excerpt)
		}
	}
	if events := apitest.IssueEventsOfType(t, handler, issue.Key, "message.deleted"); len(events) != 1 {
		t.Fatalf("the issue holds %d message.deleted events, want the one the delete appended", len(events))
	}
	apitest.WindowOwedItems(t, database)
	if windows := apitest.PostEmbeddingWindows(t, database, "message/"+message.ID); windows != 0 {
		t.Fatalf("the deleted message keeps %d embedding windows, want none: a meaning search would reach it", windows)
	}
}

func TestOwedBlocksOfAnEditedMessageAreStampedAtTheEdit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Owed blocks of an edit", "before")
	message := createSessionIssueMessage(t, handler, issue.Key, "the first body")
	apitest.EditIssueMessage(t, handler, message.ID, "the corrected body", "")

	if _, err := database.Pool.Exec(context.Background(), `
		update message_block_state set owed_at = now(), body_sha256 = null where message_id = $1
	`, message.ID); err != nil {
		t.Fatalf("owe the message a block index: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		delete from message_blocks where message_id = $1
	`, message.ID); err != nil {
		t.Fatalf("drop the blocks of the message: %v", err)
	}

	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(), "body": "answering that block", "in_reply_to": message.ID, "in_reply_to_block": "b1",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply naming a block of the message: status=%d body=%s", reply.Code, reply.Body.String())
	}

	var madeAt, createdAt, editedAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select b.made_at, m.created_at, m.edited_at
		from message_blocks b join messages m on m.id = b.message_id
		where b.message_id = $1 and b.position is not null
	`, message.ID).Scan(&madeAt, &createdAt, &editedAt); err != nil {
		t.Fatalf("read the re-indexed block: %v", err)
	}
	if !madeAt.Equal(editedAt) {
		t.Fatalf("the block was made at %s, want the time of the edit %s (created_at is %s)", madeAt, editedAt, createdAt)
	}
}

func TestDeleteMessageFailsEachPendingSend(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete with a pending send", "before")
	message := createSessionIssueMessage(t, handler, issue.Key, "the message a send is waiting on")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', 's1', 'pending')
	`, message.ID); err != nil {
		t.Fatalf("seed a pending attempt: %v", err)
	}

	apitest.DeleteIssueMessage(t, handler, message.ID, "")

	var state, failure string
	if err := database.Pool.QueryRow(context.Background(), `
		select state, coalesce(error, '') from message_deliveries where message_id = $1 and attempt = 1
	`, message.ID).Scan(&state, &failure); err != nil {
		t.Fatalf("read the attempt after the delete: %v", err)
	}
	if state != "failed" || failure != conversations.DeletedPostDeliveryErrorForTest {
		t.Fatalf("the attempt reads %q / %q, want failed with %q", state, failure, conversations.DeletedPostDeliveryErrorForTest)
	}

	receipts := apitest.IssueEventsOfType(t, handler, issue.Key, "message.delivery")
	if len(receipts) != 1 {
		t.Fatalf("the issue holds %d message.delivery receipts, want the one the settle owes", len(receipts))
	}
	var payload struct {
		MessageID string `json:"message_id"`
		Attempt   int    `json:"attempt"`
		State     string `json:"state"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(receipts[0].Payload, &payload); err != nil {
		t.Fatalf("decode the message.delivery receipt: %v", err)
	}
	if payload.MessageID != message.ID || payload.Attempt != 1 ||
		payload.State != "failed" || payload.Error != conversations.DeletedPostDeliveryErrorForTest {
		t.Fatalf("the receipt says %#v, want the failed attempt with its error", payload)
	}
}
