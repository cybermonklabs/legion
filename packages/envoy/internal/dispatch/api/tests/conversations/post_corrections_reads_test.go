//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestSessionAnswersMarksADeletedComment(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	reply := f.Comment(t, map[string]any{"body": "Use SQLite.", "ask_id": askID}, "alice")
	f.PublishOutbox(t)
	apitest.DeleteThreadComment(t, f.Handler, reply, "alice")

	item := f.Only(t, apitest.AnswersSession)
	if item.ID != reply || item.Kind != model.SessionAnswerKindComment {
		t.Fatalf("item = %+v, want the deleted comment %s in its place", item, reply)
	}
	if item.Text != "" {
		t.Fatalf("item text = %q, want no part of the deleted body", item.Text)
	}
	if item.DeletedAt == nil || item.DeletedBy == nil || item.DeletedBy.ID != "alice" {
		t.Fatalf("item mark = %v by %v, want the time of the delete and the actor that made it", item.DeletedAt, item.DeletedBy)
	}
}

func TestSessionAnswersCarriesAMessagesEditTimeAndItsDeletedMark(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	root := f.Message(t, map[string]any{"body": "The deploy is blocked on review."}, apitest.AnswersSession)
	reply := f.Message(t, map[string]any{"body": "I will review it now.", "in_reply_to": root}, "alice")
	f.PublishOutbox(t)

	apitest.EditIssueMessage(t, f.Handler, reply, "I am reviewing it now.", "alice")
	item := f.Only(t, apitest.AnswersSession)
	if item.ID != reply || item.Text != "I am reviewing it now." {
		t.Fatalf("item = %+v, want the message's current body", item)
	}
	if item.EditedAt == nil || item.EditedAt.Before(item.At) {
		t.Fatalf("item edited_at = %v, want the edit's time, after %s", item.EditedAt, item.At)
	}
	if item.DeletedAt != nil {
		t.Fatalf("item deleted_at = %v on a message that stands", item.DeletedAt)
	}

	apitest.DeleteIssueMessage(t, f.Handler, reply, "alice")
	deleted := f.Only(t, apitest.AnswersSession)
	if deleted.ID != reply || deleted.Text != "" {
		t.Fatalf("item = %+v, want the deleted message in its place with no part of its body", deleted)
	}
	if deleted.DeletedAt == nil || deleted.DeletedBy == nil || deleted.DeletedBy.ID != "alice" {
		t.Fatalf("item mark = %v by %v, want the time of the delete and the actor that made it", deleted.DeletedAt, deleted.DeletedBy)
	}
}

type myAnswersWithMarkRead struct {
	Rows []struct {
		Kind  string `json:"kind"`
		Reply *struct {
			ID        string       `json:"id"`
			Body      string       `json:"body"`
			EditedAt  *time.Time   `json:"edited_at"`
			DeletedAt *time.Time   `json:"deleted_at"`
			DeletedBy *model.Actor `json:"deleted_by"`
		} `json:"reply"`
	} `json:"rows"`
	Total int `json:"total"`
}

func TestMyAnswersCarriesAnEditedReplysEditTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "My answers and an edited reply", "A spec")
	ask := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Which day do we ship?")
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Friday, if review is done.", "ask_id": ask.ID,
	}, "alice")

	read := func() myAnswersWithMarkRead {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list my answers: status=%d body=%s", response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[myAnswersWithMarkRead](t, response)
		if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].Reply == nil || page.Rows[0].Reply.ID != reply.ID {
			t.Fatalf("page = %+v, want the one reply row", page)
		}
		return page
	}
	if row := read().Rows[0].Reply; row.EditedAt != nil {
		t.Fatalf("the row's reply edited_at = %v on a reply never edited", row.EditedAt)
	}

	edited := apitest.EditThreadComment(t, handler, reply.ID, "Thursday, review is done.", "alice")
	row := read().Rows[0].Reply
	if row.Body != "Thursday, review is done." || row.DeletedAt != nil {
		t.Fatalf("the row's reply = %+v, want the edited body standing", row)
	}
	if row.EditedAt == nil || !row.EditedAt.Equal(edited) {
		t.Fatalf("the row's reply edited_at = %v, want the edit's time %s", row.EditedAt, edited)
	}
}

func TestMyAnswersMarksADeletedReply(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "My answers and a deleted reply", "A spec")
	ask := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Which day do we ship?")
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Friday, if review is done.", "ask_id": ask.ID,
	}, "alice")

	apitest.DeleteThreadComment(t, handler, reply.ID, "alice")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list my answers: status=%d body=%s", response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[myAnswersWithMarkRead](t, response)
	if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].Reply == nil {
		t.Fatalf("page = %+v, want the one reply row", page)
	}
	row := page.Rows[0].Reply
	if row.ID != reply.ID || row.Body != "" {
		t.Fatalf("the row's reply = %+v, want the deleted reply with no part of its body", row)
	}
	if row.DeletedAt == nil || row.DeletedBy == nil || row.DeletedBy.ID != "alice" {
		t.Fatalf("the row's mark = %v by %v, want the time of the delete and the actor that made it", row.DeletedAt, row.DeletedBy)
	}
}

func TestMyRepliesMarksADeletedRootAndADeletedReply(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "My replies and a deleted post", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ship it on Friday?"}, "alice")
	reply := apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Friday works.", "reply_to": root.ID,
	})

	row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), root.ID)
	if row.DeletedAt != nil || row.Reply.DeletedAt != nil {
		t.Fatalf("row = %+v, want no mark while both posts stand", row)
	}

	apitest.DeleteThreadComment(t, handler, root.ID, "alice")
	row = apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), root.ID)
	if row.Subject != "" {
		t.Fatalf("subject = %q after the root was deleted, want no part of its body", row.Subject)
	}
	if row.DeletedAt == nil || row.DeletedBy == nil || row.DeletedBy.ID != "alice" {
		t.Fatalf("the row's mark = %v by %v, want the root's delete", row.DeletedAt, row.DeletedBy)
	}
	if row.Reply.DeletedAt != nil || row.Reply.FirstLine != "Friday works." {
		t.Fatalf("the row's reply = %+v, want the reply standing with its own text", row.Reply)
	}

	apitest.DeleteThreadComment(t, handler, reply.ID, "")
	row = apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), root.ID)
	if row.Reply.FirstLine != "" {
		t.Fatalf("the row's reply line = %q after the reply was deleted, want no part of its body", row.Reply.FirstLine)
	}
	if row.Reply.DeletedAt == nil || row.Reply.DeletedBy == nil || row.Reply.DeletedBy.Kind != "session" {
		t.Fatalf("the row's reply mark = %v by %v, want the session's delete", row.Reply.DeletedAt, row.Reply.DeletedBy)
	}
}

func TestMyRepliesCarriesTheEditTimeOfAnEditedRoot(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "My replies and an edited root", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ship it on Friday?"}, "alice")
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Friday works.", "reply_to": root.ID,
	})
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Status?"}, "alice")
	if answer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Green.", "in_reply_to": message.ID, "actor": apitest.SessionActor(),
	}); answer.Code != http.StatusCreated {
		t.Fatalf("session message reply: status=%d body=%s", answer.Code, answer.Body.String())
	}

	page := apitest.GetMyReplies(t, handler, "alice", "")
	for _, id := range []string{root.ID, message.ID} {
		if row := apitest.ReplyRow(t, page, id); row.EditedAt != nil {
			t.Fatalf("row %s edited_at = %v while its root stands as first written", id, row.EditedAt)
		}
	}

	edited := apitest.EditThreadComment(t, handler, root.ID, "Ship it on Thursday?", "alice")
	editedMessage := apitest.EditIssueMessage(t, handler, message.ID, "Status, please?", "alice")
	page = apitest.GetMyReplies(t, handler, "alice", "")
	row := apitest.ReplyRow(t, page, root.ID)
	if row.Subject != "Ship it on Thursday?" || row.DeletedAt != nil {
		t.Fatalf("comment row = %+v, want the edited root standing", row)
	}
	if row.EditedAt == nil || !row.EditedAt.Equal(edited) {
		t.Fatalf("comment row edited_at = %v, want the root's edit at %s", row.EditedAt, edited)
	}
	messageRow := apitest.ReplyRow(t, page, message.ID)
	if messageRow.Subject != "Status, please?" {
		t.Fatalf("message row subject = %q, want the edited root's", messageRow.Subject)
	}
	if messageRow.EditedAt == nil || editedMessage.EditedAt == nil || !messageRow.EditedAt.Equal(*editedMessage.EditedAt) {
		t.Fatalf("message row edited_at = %v, want the root's edit at %v", messageRow.EditedAt, editedMessage.EditedAt)
	}
}
