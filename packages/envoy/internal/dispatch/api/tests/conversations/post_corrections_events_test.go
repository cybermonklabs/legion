//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func decodedIssueEvents(t *testing.T, handler http.Handler, issueKey string) []struct {
	Type    string
	Payload map[string]any
} {
	t.Helper()
	read := []struct {
		Type    string
		Payload map[string]any
	}{}
	for _, event := range apitest.IssueEvents(t, handler, issueKey) {
		payload := map[string]any{}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode %s payload %s: %v", event.Type, event.Payload, err)
		}
		read = append(read, struct {
			Type    string
			Payload map[string]any
		}{Type: event.Type, Payload: payload})
	}
	return read
}

func onePayloadOfType(t *testing.T, handler http.Handler, issueKey, eventType string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, event := range decodedIssueEvents(t, handler, issueKey) {
		if event.Type == eventType {
			found = append(found, event.Payload)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the issue holds %d %s events, want the one the write appended", len(found), eventType)
	}
	return found[0]
}

func TestTheFourCorrectionEventsCarryTheirBodiesAndTheirMarks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The correction events", "A spec")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the first comment body"}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "the first message body"}, "alice")

	edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID,
		map[string]any{"body": "the comment body that replaces it"}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	if payload := onePayloadOfType(t, handler, issue.Key, "comment.edited"); payload["body"] != "the comment body that replaces it" {
		t.Fatalf("the comment.edited payload body = %v, want the new body", payload["body"])
	}
	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
	apitest.EditIssueMessage(t, handler, message.ID, "the message body that replaces it", "alice")
	if payload := onePayloadOfType(t, handler, issue.Key, "message.edited"); payload["body"] != "the message body that replaces it" {
		t.Fatalf("the message.edited payload body = %v, want the new body", payload["body"])
	}
	apitest.DeleteIssueMessage(t, handler, message.ID, "alice")

	var order []string
	corrections := map[string]bool{
		"comment.edited": true, "comment.deleted": true, "message.edited": true, "message.deleted": true,
	}
	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		if corrections[event.Type] {
			order = append(order, event.Type)
		}
	}
	want := []string{"comment.edited", "comment.deleted", "message.edited", "message.deleted"}
	if !slices.Equal(order, want) {
		t.Fatalf("the issue's correction events = %v, want %v in the order they were written", order, want)
	}

	commentDeleted := onePayloadOfType(t, handler, issue.Key, "comment.deleted")
	requireNoBody(t, "comment.deleted", commentDeleted)
	requirePayloadKeys(t, "comment.deleted", commentDeleted, "id", "issue_key", "author", "reply_to", "ask_id")
	if commentDeleted["id"] != comment.ID {
		t.Fatalf("the comment.deleted payload names %v, want the comment %s", commentDeleted["id"], comment.ID)
	}
	requireDeletedMark(t, "comment.deleted", commentDeleted, "alice")

	messageDeleted := onePayloadOfType(t, handler, issue.Key, "message.deleted")
	requireNoBody(t, "message.deleted", messageDeleted)
	requirePayloadKeys(t, "message.deleted", messageDeleted, "id", "issue_key", "author", "in_reply_to", "target")
	if messageDeleted["id"] != message.ID {
		t.Fatalf("the message.deleted payload names %v, want the message %s", messageDeleted["id"], message.ID)
	}
	requireDeletedMark(t, "message.deleted", messageDeleted, "alice")
}

func requireNoBody(t *testing.T, eventType string, payload map[string]any, more ...string) {
	t.Helper()
	if body, present := payload["body"]; present && body != "" {
		t.Fatalf("the %s payload body = %v, want no body at all", eventType, body)
	}
	for _, key := range more {
		if value, present := payload[key]; present && value != nil && value != false {
			t.Fatalf("the %s payload carries %s = %v, which gives part of the body it must not carry", eventType, key, value)
		}
	}
}

func requirePayloadKeys(t *testing.T, eventType string, payload map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, present := payload[key]; !present {
			t.Fatalf("the %s payload = %v, want the routing field %s", eventType, payload, key)
		}
	}
}

func requireDeletedMark(t *testing.T, eventType string, payload map[string]any, by string) {
	t.Helper()
	if at, _ := payload["deleted_at"].(string); at == "" {
		t.Fatalf("the %s payload deleted_at = %v, want the time of the delete", eventType, payload["deleted_at"])
	}
	actor, _ := payload["deleted_by"].(map[string]any)
	if actor == nil || actor["id"] != by {
		t.Fatalf("the %s payload deleted_by = %v, want the actor %s", eventType, payload["deleted_by"], by)
	}
}

func storedThreadRootID(t *testing.T, database *store.Store, eventType, id string) (string, bool) {
	t.Helper()
	var root *string
	if err := database.Pool.QueryRow(context.Background(), `
		select payload->>'thread_root_id' from events where type = $1 and payload->>'id' = $2 order by id desc limit 1
	`, eventType, id).Scan(&root); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, id, err)
	}
	if root == nil {
		return "", false
	}
	return *root, true
}

func TestACommentsCorrectionsCarryItsThreadRootAndTheLoginsOnItsThread(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A corrected thread", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Who reviews this?"}, "alice")
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "I will.", "reply_to": root.ID}, "bob")
	created, carried := apitest.ThreadLoginsOf(t, database, "comment.created", reply.ID)
	if !carried || !slices.Equal(created, []string{"alice", "bob"}) {
		t.Fatalf("the reply's comment.created thread_logins = %#v (carried %v), want alice and bob", created, carried)
	}
	if rootID, _ := storedThreadRootID(t, database, "comment.created", reply.ID); rootID != root.ID {
		t.Fatalf("the reply's comment.created thread_root_id = %q, want its reply_to %s", rootID, root.ID)
	}

	apitest.EditThreadComment(t, handler, reply.ID, "I will, on Friday.", "bob")
	apitest.DeleteThreadComment(t, handler, reply.ID, "bob")
	apitest.EditThreadComment(t, handler, root.ID, "Who reviews this today?", "alice")
	apitest.DeleteThreadComment(t, handler, root.ID, "alice")

	for _, eventType := range []string{"comment.edited", "comment.deleted"} {
		if rootID, carried := storedThreadRootID(t, database, eventType, reply.ID); rootID != root.ID {
			t.Fatalf("the reply's %s thread_root_id = %q (carried %v), want its reply_to %s, as its comment.created carried", eventType, rootID, carried, root.ID)
		}
		apitest.RequireThreadLogins(t, database, eventType, reply.ID, created...)
		if rootID, carried := storedThreadRootID(t, database, eventType, root.ID); carried {
			t.Fatalf("the root comment's %s thread_root_id = %q, want none: a root heads its own thread", eventType, rootID)
		}
		apitest.RequireThreadLogins(t, database, eventType, root.ID, "alice", "bob")
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryEventOfADeletedCommentGivesNoBodyAndKeepsTheReplysFrozenPreview(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A deleted comment's events", "A spec")
	const phrase = "the withdrawn claim no reader may meet again"
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       phrase + "\n\n" + apitest.ParagraphBody(3, 15_000),
		"anchor":     map[string]any{"artifact": "spec", "quote": "A spec"},
		"suggestion": map[string]string{"replace_with": "the withdrawn replacement"},
	}, "alice")
	resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
	if resolved.Code != http.StatusOK {
		t.Fatalf("resolve the comment: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the reply that quotes it", "reply_to": comment.ID, "reply_to_block": "b1",
	}, "bob")
	if reply.ReplyBlock == nil || reply.ReplyBlock.Text != phrase {
		t.Fatalf("the reply's block preview = %#v, want the deleted comment's own text frozen into it", reply.ReplyBlock)
	}
	carried := map[string]bool{}
	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		if event.Payload["id"] != comment.ID {
			continue
		}
		if body, _ := event.Payload["body"].(string); body != "" {
			carried["body"] = true
		}
		if event.Payload["body_truncated"] == true {
			carried["body_truncated"] = true
		}
		if event.Payload["suggestion"] != nil {
			carried["suggestion"] = true
		}
	}
	if !carried["body"] || !carried["body_truncated"] || !carried["suggestion"] {
		t.Fatalf("the standing comment's events carry %v, want a body, body_truncated and a suggestion", carried)
	}

	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")

	frozen := 0
	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		if event.Payload["id"] == comment.ID {
			requireNoBody(t, event.Type, event.Payload, "body_truncated", "suggestion")
			requireDeletedMark(t, event.Type, event.Payload, "alice")
			continue
		}
		block, _ := event.Payload["reply_block"].(map[string]any)
		if block != nil && block["text"] == phrase {
			frozen++
		}
	}
	if frozen != 1 {
		t.Fatalf("the reply's frozen block preview is in %d events, want the one comment.created that froze it", frozen)
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?limit=200", nil, "alice")
	if count := strings.Count(listed.Body.String(), phrase); count != 1 {
		t.Fatalf("the issue's events hold the deleted text %d times, want the reply's one frozen preview", count)
	}
}

func TestEveryEventOfADeletedMessageGivesNoBodyAndKeepsTheReplysFrozenPreview(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A deleted message's events", "A spec")
	const phrase = "the withdrawn message no reader may meet again"
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": phrase + "\n\n" + apitest.ParagraphBody(3, 15_000)}, "alice")
	apitest.EditIssueMessage(t, handler, message.ID, phrase+", corrected once", "alice")
	reply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "the reply that quotes it", "in_reply_to": message.ID,
	}, "bob")
	carried := map[string]bool{}
	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		if event.Payload["id"] != message.ID {
			continue
		}
		if body, _ := event.Payload["body"].(string); body != "" {
			carried["body"] = true
		}
		if event.Payload["body_truncated"] == true {
			carried["body_truncated"] = true
		}
	}
	if !carried["body"] || !carried["body_truncated"] {
		t.Fatalf("the standing message's events carry %v, want a body and body_truncated", carried)
	}

	apitest.DeleteIssueMessage(t, handler, message.ID, "alice")

	frozen := 0
	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		if event.Payload["id"] == message.ID {
			requireNoBody(t, event.Type, event.Payload, "body_truncated")
			requireDeletedMark(t, event.Type, event.Payload, "alice")
			continue
		}
		if event.Payload["id"] == reply.ID {
			if preview, _ := event.Payload["reply_body"].(string); strings.Contains(preview, phrase) {
				frozen++
			}
		}
	}
	if frozen != 1 {
		t.Fatalf("the reply's frozen preview of the deleted message is in %d of the reply's events, want the one that froze it", frozen)
	}
}

// TestAReplyEditedAfterItsPostWasDeletedStoresNothingOfTheDeletedWords: the event of such an edit takes no keys of the
// deleted message, so everybody who may read the reply may read it. The edit before the deletion shows that an edit stores
// those words while they stand.
func TestAReplyEditedAfterItsPostWasDeletedStoresNothingOfTheDeletedWords(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reply that outlives its post", "A spec")
	const word = "zarquonfar"
	parent := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The " + word + " stands here.\n\nIts second paragraph."}, "alice")
	newestEdit := func(reply string) (stored string, payload map[string]any) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select payload::text from events
			where type = 'message.edited' and payload ->> 'id' = $1 order by id desc limit 1`, reply).Scan(&stored); err != nil {
			t.Fatalf("read the newest edit of reply %s: %v", reply, err)
		}
		if err := json.Unmarshal([]byte(stored), &payload); err != nil {
			t.Fatal(err)
		}
		return stored, payload
	}
	replies := map[string]string{}
	for name, block := range map[string]map[string]any{
		"plain":   {},
		"block":   {"in_reply_to_block": "b1"},
		"quoting": {"in_reply_to_block": "b1", "quote": word},
	} {
		input := map[string]any{"body": "a reply", "in_reply_to": parent.ID}
		maps.Copy(input, block)
		replies[name] = apitest.CreateIssueMessage(t, handler, issue.Key, input, "bob").ID
		apitest.EditIssueMessage(t, handler, replies[name], "a reply, corrected once", "bob")
		if stored, _ := newestEdit(replies[name]); !strings.Contains(stored, word) {
			t.Fatalf("control: the edit of the %s reply stores nothing of the standing message: %s", name, stored)
		}
	}

	apitest.DeleteIssueMessage(t, handler, parent.ID, "alice")

	for name, reply := range replies {
		apitest.EditIssueMessage(t, handler, reply, "a reply, corrected twice", "bob")
		stored, payload := newestEdit(reply)
		if payload["body"] != "a reply, corrected twice" {
			t.Fatalf("the newest edit of the %s reply is not the one after the deletion: %s", name, stored)
		}
		if _, held := payload["reply_body"]; held || strings.Contains(stored, word) {
			t.Errorf("the edit of the %s reply after the deletion stores words of the deleted message: %s", name, stored)
		}
		if name == "plain" {
			continue
		}
		block, _ := payload["reply_block"].(map[string]any)
		if block == nil || block["block_id"] != "b1" || block["text"] != "" || block["quote"] != nil || block["occurrence"] != nil {
			t.Errorf("the edit of the %s reply stores reply_block %v, want its block named and no text or quote", name, payload["reply_block"])
		}
	}
}

func TestAReplysDeleteEventCarriesNoTextOfThePostItAnswers(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reply's delete event", "A spec")
	const phrase = "the standing parent whose words its replies quote"
	parent := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": phrase + "\n\nIts second paragraph."}, "alice")
	plain := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "a plain reply to withdraw", "in_reply_to": parent.ID,
	}, "bob")
	block := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "a block reply to withdraw", "in_reply_to": parent.ID, "in_reply_to_block": "b1",
	}, "bob")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": phrase}, "alice")
	commentReply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "a comment reply to withdraw", "reply_to": comment.ID, "reply_to_block": "b1",
	}, "bob")
	quotes := func(payload map[string]any) bool {
		preview, _ := payload["reply_body"].(string)
		blockText := ""
		if quoted, _ := payload["reply_block"].(map[string]any); quoted != nil {
			blockText, _ = quoted["text"].(string)
		}
		return strings.Contains(preview, phrase) || strings.Contains(blockText, phrase)
	}
	replies := []string{plain.ID, block.ID, commentReply.ID}
	for _, id := range replies {
		froze := false
		for _, event := range decodedIssueEvents(t, handler, issue.Key) {
			if event.Payload["id"] == id && quotes(event.Payload) {
				froze = true
			}
		}
		if !froze {
			t.Fatalf("no event of reply %s quotes its parent before the delete, so its delete event proves nothing", id)
		}
	}

	apitest.DeleteIssueMessage(t, handler, plain.ID, "bob")
	apitest.DeleteIssueMessage(t, handler, block.ID, "bob")
	apitest.DeleteThreadComment(t, handler, commentReply.ID, "bob")

	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		if id, _ := event.Payload["id"].(string); !slices.Contains(replies, id) {
			continue
		}
		if event.Type != "message.deleted" && event.Type != "comment.deleted" {
			continue
		}
		if quotes(event.Payload) {
			t.Fatalf("the %s of reply %s carries reply_body %q and reply_block %v, its parent's text: a delete event writes no copy of another post's text",
				event.Type, event.Payload["id"], event.Payload["reply_body"], event.Payload["reply_block"])
		}
	}
}

func TestEveryEventOfAnEditedPostCarriesTheTimeOfItsLastEdit(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An edited post's events", "A spec")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the comment as first written"}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "the message as first written"}, "alice")
	standing := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "the message nobody edits"}, "alice")

	commentEdited := apitest.EditThreadComment(t, handler, comment.ID, "the comment as corrected", "alice")
	apitest.EditIssueMessage(t, handler, message.ID, "the message as corrected once", "alice")
	messageEdited := apitest.EditIssueMessage(t, handler, message.ID, "the message as corrected twice", "alice").EditedAt
	if messageEdited == nil {
		t.Fatal("the second edit of the message answered no edited_at")
	}

	want := map[string]struct {
		at      *time.Time
		created string
	}{
		comment.ID:  {at: &commentEdited, created: "the comment as first written"},
		message.ID:  {at: messageEdited, created: "the message as first written"},
		standing.ID: {at: nil, created: "the message nobody edits"},
	}
	read := map[string]int{}
	for _, event := range decodedIssueEvents(t, handler, issue.Key) {
		id, _ := event.Payload["id"].(string)
		post, found := want[id]
		if !found {
			continue
		}
		read[id]++
		at, _ := event.Payload["edited_at"].(string)
		if post.at == nil {
			if at != "" {
				t.Fatalf("the %s payload of a post nobody edited carries edited_at %q", event.Type, at)
			}
		} else if parsed, err := time.Parse(time.RFC3339Nano, at); err != nil || !parsed.Equal(*post.at) {
			t.Fatalf("the %s payload of %s edited_at = %v, want the post's last edit at %s", event.Type, id, event.Payload["edited_at"], post.at)
		}
		if strings.HasSuffix(event.Type, ".created") && event.Payload["body"] != post.created {
			t.Fatalf("the %s payload of %s body = %v, want the body as first written", event.Type, id, event.Payload["body"])
		}
	}
	if read[comment.ID] != 2 || read[message.ID] != 3 || read[standing.ID] != 1 {
		t.Fatalf("the issue's events of the three posts = %v, want 2, 3 and 1", read)
	}
}
