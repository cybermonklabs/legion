//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func refusedAsDeleted(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusConflict || code != "POST_DELETED" {
		t.Fatalf("%s on a deleted post: status=%d body=%s, want 409 POST_DELETED",
			name, response.Code, response.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryWriteThatAddsToADeletedPostIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A deleted post refuses", "before")

	suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Say this instead.",
		"anchor":     map[string]any{"artifact": "spec", "quote": "before"},
		"suggestion": map[string]string{"replace_with": "after"},
	}, "alice")
	apitest.DeleteThreadComment(t, handler, suggestion.ID, "alice")

	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the withdrawn comment", "actor": apitest.SessionActor(),
	}, "")
	apitest.DeleteThreadComment(t, handler, comment.ID, "")

	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the withdrawn message")
	if _, err := database.Pool.Exec(context.Background(),
		`update messages set target = 'session:s1' where id = $1`, message.ID); err != nil {
		t.Fatalf("target the message: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', $2, 'pending')
	`, message.ID, apitest.SessionActor()["id"]); err != nil {
		t.Fatalf("seed the attempt the session answers: %v", err)
	}
	apitest.DeleteIssueMessage(t, handler, message.ID, "")

	t.Run("accept a suggestion", func(t *testing.T) {
		refusedAsDeleted(t, "accept", apitest.PutCommentState(t, handler, suggestion.ID, "accepted", "alice"))
	})
	t.Run("reject a suggestion", func(t *testing.T) {
		refusedAsDeleted(t, "reject", apitest.PutCommentState(t, handler, suggestion.ID, "rejected", "alice"))
	})
	t.Run("reply to a comment", func(t *testing.T) {
		refusedAsDeleted(t, "reply", apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v2/comments/"+comment.ID+"/replies", map[string]any{
				"actor": apitest.SessionActor(), "attempt": 1, "body": "answering it",
			}))
	})
	t.Run("reply to a message", func(t *testing.T) {
		refusedAsDeleted(t, "reply", apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v2/messages/"+message.ID+"/replies", map[string]any{
				"actor": apitest.SessionActor(), "attempt": 1, "body": "answering it",
			}))
	})
	t.Run("deliver a comment again", func(t *testing.T) {
		refusedAsDeleted(t, "retry the mention", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v2/comments/"+comment.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice"))
	})
	t.Run("deliver a message again", func(t *testing.T) {
		refusedAsDeleted(t, "retry the send", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v2/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice"))
	})
	t.Run("edit a deleted comment", func(t *testing.T) {
		response := apitest.SessionRequest(t, handler, http.MethodPatch,
			"/api/v2/comments/"+comment.ID, map[string]any{"actor": apitest.SessionActor(), "body": "a second body", "words_revision": nil})
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusGone || code != "COMMENT_DELETED" {
			t.Fatalf("edit of a deleted comment: status=%d body=%s, want 410 COMMENT_DELETED", response.Code, response.Body.String())
		}
	})
	t.Run("edit a deleted message", func(t *testing.T) {
		refusedAsDeleted(t, "edit", apitest.SessionRequest(t, handler, http.MethodPatch,
			"/api/v2/messages/"+message.ID, map[string]any{"actor": apitest.SessionActor(), "body": "a second body"}))
	})
	t.Run("delete a deleted comment", func(t *testing.T) {
		apitest.WantStatus(t, "the second delete", apitest.SessionRequest(t, handler, http.MethodDelete,
			"/api/v2/comments/"+comment.ID, map[string]any{"actor": apitest.SessionActor()}), http.StatusOK)
	})
	t.Run("delete a deleted message", func(t *testing.T) {
		refusedAsDeleted(t, "delete", apitest.SessionRequest(t, handler, http.MethodDelete,
			"/api/v2/messages/"+message.ID, map[string]any{"actor": apitest.SessionActor()}))
	})

	if stored := testserver.ReadThreadComment(t, handler, comment.ID); stored.Body != "" || stored.DeletedAt == nil {
		t.Fatalf("the deleted comment after the refused writes = %#v, want the mark and no body", stored)
	}
	var replies int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from messages where in_reply_to = $1`, message.ID).Scan(&replies); err != nil {
		t.Fatalf("count the replies of the deleted message: %v", err)
	}
	if replies != 0 {
		t.Fatalf("the deleted message holds %d replies, want none: each reply was refused", replies)
	}
}

func TestAFollowUpUnderADeletedAnswerIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A follow-up under a withdrawn answer", "before")
	message := apitest.CreateIssueMessage(t, handler, issue.Key,
		map[string]any{"body": "the message the session answers"}, "alice")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', $2, 'pending')
	`, message.ID, apitest.SessionActor()["id"]); err != nil {
		t.Fatalf("seed the attempt the session answers: %v", err)
	}

	answered := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/messages/"+message.ID+"/replies?follow_up=true",
		map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "the answer it withdraws"})
	if answered.Code != http.StatusCreated {
		t.Fatalf("the session answers the delivery: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.DecodeBody[replyResponse](t, answered)
	apitest.DeleteIssueMessage(t, handler, answer.ID, "")

	refusedAsDeleted(t, "a follow-up under the deleted answer", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v2/messages/"+message.ID+"/replies?follow_up=true",
		map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "more, under the answer it withdrew"}))

	var replies int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from messages where in_reply_to = $1`, answer.ID).Scan(&replies); err != nil {
		t.Fatalf("count the replies of the deleted answer: %v", err)
	}
	if replies != 0 {
		t.Fatalf("the deleted answer holds %d replies, want none: the follow-up was refused", replies)
	}
}

func TestAStoredAnswerThatGoesAgainAfterItsPostIsDeletedIsAnsweredAsStored(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An answer that goes again", "before")
	session, another := apitest.SessionActor(), map[string]any{"kind": "session", "id": "session-another"}
	target := "session:" + session["id"].(string)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("seed the attempt the session answers: %v", err)
		}
	}
	sentComment := func(t *testing.T) string {
		id := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Which host?"}, "alice").ID
		exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, id, target)
		exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, $2, 1, 'steer', $3, 'pending')`, id, target, session["id"])
		return id
	}
	sentMessage := func(t *testing.T) string {
		id := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Which host?"}, "alice").ID
		exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state)
			values ($1, 1, 'steer', $2, 'pending')`, id, session["id"])
		return id
	}
	deleteComment := func(t *testing.T, id string) { apitest.DeleteThreadComment(t, handler, id, "alice") }
	deleteMessage := func(t *testing.T, id string) { apitest.DeleteIssueMessage(t, handler, id, "alice") }

	for _, route := range []struct {
		path     string
		sent     func(*testing.T) string
		delete   func(*testing.T, string)
		messages bool
	}{
		{path: "/api/v1/comments/{id}/reply", sent: sentComment, delete: deleteComment},
		{path: "/api/v2/comments/{id}/replies", sent: sentComment, delete: deleteComment},
		{path: "/api/v1/messages/{id}/reply", sent: sentMessage, delete: deleteMessage, messages: true},
		{path: "/api/v2/messages/{id}/replies", sent: sentMessage, delete: deleteMessage, messages: true},
	} {
		send := func(t *testing.T, id, query, member, text string, actor map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.SessionRequest(t, handler, http.MethodPost, strings.ReplaceAll(route.path, "{id}", id)+query,
				map[string]any{"actor": actor, "attempt": 1, member: text})
		}
		answered := func(t *testing.T, response *httptest.ResponseRecorder, status int) map[string]any {
			t.Helper()
			if response.Code != status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), status)
			}
			return apitest.DecodeBody[map[string]any](t, response)
		}
		t.Run("an answer on "+route.path, func(t *testing.T) {
			id := route.sent(t)
			stored := answered(t, send(t, id, "", "body", "The second one.", session), http.StatusCreated)
			route.delete(t, id)
			again := answered(t, send(t, id, "", "body", "The second one.", session), http.StatusOK)
			if again["id"] != stored["id"] || again["body"] != "The second one." {
				t.Errorf("the answer that went again got %v, want the stored %v", again, stored)
			}
			refusedAsDeleted(t, "another session's answer", send(t, id, "", "body", "The second one.", another))
		})
		t.Run("an error report on "+route.path, func(t *testing.T) {
			id := route.sent(t)
			answered(t, send(t, id, "", "error", "the host is gone", session), http.StatusOK)
			route.delete(t, id)
			again := answered(t, send(t, id, "", "error", "the host is gone", session), http.StatusOK)
			if again["state"] != "failed" || again["error"] != "the host is gone" {
				t.Errorf("the error report that went again got %v, want the failed attempt", again)
			}
			refusedAsDeleted(t, "a first answer after the error report", send(t, id, "", "body", "The second one.", session))
			refusedAsDeleted(t, "another session's error report", send(t, id, "", "error", "the host is gone", another))
		})
		t.Run("a first answer on "+route.path, func(t *testing.T) {
			id := route.sent(t)
			route.delete(t, id)
			refusedAsDeleted(t, "a first answer", send(t, id, "", "body", "The second one.", session))
			refusedAsDeleted(t, "a first error report", send(t, id, "", "error", "the host is gone", session))
		})
		if !route.messages {
			continue
		}
		t.Run("a follow-up on "+route.path, func(t *testing.T) {
			id := route.sent(t)
			answered(t, send(t, id, "", "body", "The second one.", session), http.StatusCreated)
			stored := answered(t, send(t, id, "?follow_up=true", "body", "It is up again.", session), http.StatusCreated)
			route.delete(t, id)
			again := answered(t, send(t, id, "?follow_up=true", "body", "It is up again.", session), http.StatusOK)
			if again["id"] != stored["id"] || again["duplicate"] != true {
				t.Errorf("the follow-up that went again got %v, want the stored %v marked duplicate", again, stored)
			}
			refusedAsDeleted(t, "a follow-up with new text", send(t, id, "?follow_up=true", "body", "It is down again.", session))
		})
	}
}

func TestAReplyIsRefusedByADeleteThatCommitsWhileItWaitsForTheOwnerLock(t *testing.T) {
	t.Parallel()
	write := testserver.SessionReplyWrite(t,
		func(t *testing.T, answer *httptest.ResponseRecorder, fixture testserver.ItemRowFixture, messageID string) {
			refusedAsDeleted(t, "a reply the delete beat to the issue's owner lock", answer)
			if replies := fixture.RowCount(t, `select count(*) from messages where in_reply_to = $1`, messageID); replies != 0 {
				t.Fatalf("the deleted message holds %d replies, want none: the reply was refused", replies)
			}
		},
		func(t *testing.T, holder pgx.Tx, _ testserver.ItemRowFixture, messageID string) {
			t.Helper()
			if _, err := holder.Exec(t.Context(), `
				update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb
				where id = $1
			`, messageID); err != nil {
				t.Fatalf("delete the message inside the reply's window: %v", err)
			}
		})
	apitest.HoldWriterBehindOwnerLock(t, "POST /api/v1/messages/{id}/reply (replyMessage)", write)
}

func TestAReplyWhoseSessionUseOutlastsItsLimitIsFoundBehindTheOwnerLock(t *testing.T) {
	t.Parallel()
	write := testserver.SessionReplyWrite(t,
		func(t *testing.T, answer *httptest.ResponseRecorder, _ testserver.ItemRowFixture, _ string) {
			apitest.WantStatus(t, "the reply once the owner lock was released", answer, http.StatusCreated)
		}, nil)
	apitest.SeedExec(t, write.Database, "a use of a session that outlasts its limit", fmt.Sprintf(`
		create function test_slow_use() returns trigger language plpgsql as
			$$ begin perform pg_sleep(%f); return new; end $$;
		create trigger test_slow_use before insert on agent_sessions
			for each row execute function test_slow_use();
	`, (core.SessionUseTimeoutForTest+time.Second/2).Seconds()))
	before := write.Pid()
	apitest.HoldWriterBehindOwnerLock(t, "POST /api/v1/messages/{id}/reply (replyMessage)", write)
	if write.Pid() == before {
		t.Fatalf("the use of the session closed no connection: the reply stayed on backend %d, so this shows nothing", before)
	}
}

func TestThreadReplyToADeletedPostIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A deleted post takes no reply", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the withdrawn comment"}, "alice")
	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")

	document := testserver.CreateProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
		map[string]any{"body": "the withdrawn document comment"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the document comment: status=%d body=%s", created.Code, created.Body.String())
	}
	documentComment := apitest.DecodeBody[model.Comment](t, created)
	apitest.DeleteThreadComment(t, handler, documentComment.ID, "alice")

	message := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the withdrawn message")
	apitest.DeleteIssueMessage(t, handler, message.ID, "")

	t.Run("reply to a deleted comment on its issue", func(t *testing.T) {
		refusedAsDeleted(t, "thread reply", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v2/issues/"+issue.Key+"/comments", map[string]any{
				"body": "answering the withdrawn comment", "reply_to": comment.ID,
			}, "bob"))
	})
	t.Run("reply naming a block of a deleted comment", func(t *testing.T) {
		refusedAsDeleted(t, "thread reply to a block", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v2/issues/"+issue.Key+"/comments", map[string]any{
				"body": "answering its first block", "reply_to": comment.ID, "reply_to_block": "b1",
			}, "bob"))
	})
	t.Run("reply to a deleted comment on a document", func(t *testing.T) {
		refusedAsDeleted(t, "document thread reply", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
				"body": "answering the withdrawn document comment", "reply_to": documentComment.ID,
			}, "bob"))
	})
	t.Run("reply to a deleted message", func(t *testing.T) {
		refusedAsDeleted(t, "thread reply", apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v2/issues/"+issue.Key+"/messages", map[string]any{
				"actor": apitest.SessionActor(), "body": "answering the withdrawn message", "in_reply_to": message.ID,
			}))
	})

	t.Run("reply to a comment nobody deleted", func(t *testing.T) {
		live := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the comment that stands"}, "alice")
		reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "answering it", "reply_to": live.ID,
		}, "bob")
		if reply.ReplyTo == nil || *reply.ReplyTo != live.ID {
			t.Fatalf("the reply to a live comment = %#v, want it under %s", reply, live.ID)
		}
	})
	t.Run("reply to a message nobody deleted", func(t *testing.T) {
		live := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the message that stands")
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages",
			map[string]any{"actor": apitest.SessionActor(), "body": "answering it", "in_reply_to": live.ID})
		if response.Code != http.StatusCreated {
			t.Fatalf("reply to a live message: status=%d body=%s, want 201", response.Code, response.Body.String())
		}
		if reply := apitest.DecodeBody[model.Message](t, response); reply.InReplyTo == nil || *reply.InReplyTo != live.ID {
			t.Fatalf("the reply to a live message = %#v, want it under %s", reply, live.ID)
		}
	})

	for _, deleted := range []model.Comment{comment, documentComment} {
		if thread := apitest.ReadCommentThread(t, handler, deleted.ID); len(thread.Replies) != 0 {
			t.Fatalf("the deleted comment holds %#v, want no reply: each reply was refused", thread.Replies)
		}
	}
	var replies int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from messages where in_reply_to = $1`, message.ID).Scan(&replies); err != nil {
		t.Fatalf("count the replies of the deleted message: %v", err)
	}
	if replies != 0 {
		t.Fatalf("the deleted message holds %d replies, want none: the reply was refused", replies)
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryWriteThatMovesNoTextStandsOnADeletedPost(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A deleted post stands", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the withdrawn root"}, "alice")
	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")

	t.Run("resolve the thread", func(t *testing.T) {
		resolved := apitest.PutCommentState(t, handler, comment.ID, "resolved", "alice")
		if resolved.Code != http.StatusOK {
			t.Fatalf("resolve a deleted thread: status=%d body=%s, want 200", resolved.Code, resolved.Body.String())
		}
		if read := apitest.DecodeBody[model.Comment](t, resolved); !read.Resolved || read.DeletedAt == nil {
			t.Fatalf("the resolved comment = %#v, want it resolved and still deleted", read)
		}
	})
	t.Run("reopen the thread", func(t *testing.T) {
		reopened := apitest.PutCommentState(t, handler, comment.ID, "open", "alice")
		if reopened.Code != http.StatusOK {
			t.Fatalf("reopen a deleted thread: status=%d body=%s, want 200", reopened.Code, reopened.Body.String())
		}
		if read := apitest.DecodeBody[model.Comment](t, reopened); read.Resolved || read.DeletedAt == nil {
			t.Fatalf("the reopened comment = %#v, want it open and still deleted", read)
		}
	})

	direct := apitest.SeedConversationMessage(t, database, model.Actor{Kind: "user", ID: "alice"},
		"take this as your turn", "session:session-0123456789abcdef")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'aside', 'session-0123456789abcdef', 'sent', '{"kind":"user","id":"alice"}'::jsonb)
	`, direct); err != nil {
		t.Fatalf("seed the attempt the session accepts: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update messages set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb, body = ''
		where id = $1
	`, direct); err != nil {
		t.Fatalf("mark the message deleted: %v", err)
	}
	t.Run("accept a delivery", func(t *testing.T) {
		accepted := apitest.SessionRequest(t, handler, http.MethodPut,
			"/api/v2/messages/"+direct+"/deliveries/1/state", map[string]any{"state": "accepted", "actor": apitest.SessionActor()})
		if accepted.Code != http.StatusOK {
			t.Fatalf("accept an attempt of a deleted message: status=%d body=%s, want 200",
				accepted.Code, accepted.Body.String())
		}
	})
}

func TestEditAndDeleteOfAPostOfAClosedIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Correct a closed issue's posts", "before")
	edited := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the first body"}, "alice")
	deleted := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "the withdrawn comment"}, "alice")
	editedMessage := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the message's first body")
	deletedMessage := apitest.CreateSessionIssueMessage(t, handler, issue.Key, "the withdrawn message")
	apitest.CloseIssue(t, handler, issue.Key)

	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+edited.ID,
		map[string]any{"body": "the corrected body", "words_revision": nil}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("edit a comment of a closed issue: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if comment := apitest.DecodeBody[model.Comment](t, response); comment.Body != "the corrected body" {
		t.Fatalf("the edited comment = %#v, want the corrected body", comment)
	}
	if comment := apitest.DeleteThreadComment(t, handler, deleted.ID, "alice"); comment.DeletedAt == nil {
		t.Fatalf("the deleted comment of a closed issue = %#v, want the mark", comment)
	}
	if message := apitest.EditIssueMessage(t, handler, editedMessage.ID, "the message's corrected body", ""); message.EditedAt == nil {
		t.Fatalf("the edited message of a closed issue = %#v, want edited_at", message)
	}
	if message := apitest.DeleteIssueMessage(t, handler, deletedMessage.ID, ""); message.DeletedAt == nil {
		t.Fatalf("the deleted message of a closed issue = %#v, want the mark", message)
	}

	resolved := apitest.PutCommentState(t, handler, edited.ID, "resolved", "alice")
	code, _ := testserver.RefusalOf(t, resolved)
	if resolved.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("resolve a comment of a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED",
			resolved.Code, resolved.Body.String())
	}
}

func TestEditAndDeleteOfAnAnchoredPostOfAClosedIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Correct a closed issue's anchored posts",
		"The quick brown fox jumps")
	edited := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the first body", "anchor": map[string]any{"artifact": "spec", "quote": "quick"},
	}, "alice")
	deleted := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the withdrawn comment", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
	}, "alice")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the anchored root", "anchor": map[string]any{"artifact": "spec", "quote": "jumps"},
	}, "alice")
	for _, comment := range []model.Comment{edited, deleted, root} {
		if comment.Anchor == nil || comment.Anchor.MarkID == "" {
			t.Fatalf("the comment was created as %#v, want it anchored to a mark", comment)
		}
	}
	editedReply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the reply's first body", "reply_to": root.ID,
	}, "alice")
	deletedReply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the withdrawn reply", "reply_to": root.ID,
	}, "alice")
	apitest.CloseIssue(t, handler, issue.Key)

	for _, test := range []struct{ name, id, body string }{
		{name: "an anchored comment", id: edited.ID, body: "the corrected body"},
		{name: "a reply to an anchored root", id: editedReply.ID, body: "the reply's corrected body"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+test.id,
			map[string]any{"body": test.body, "words_revision": nil}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("edit %s of a closed issue: status=%d body=%s, want 200",
				test.name, response.Code, response.Body.String())
		}
		if comment := apitest.DecodeBody[model.Comment](t, response); comment.Body != test.body {
			t.Fatalf("the edited %s = %#v, want the body %q", test.name, comment, test.body)
		}
	}
	for _, test := range []struct{ name, id string }{
		{name: "an anchored comment", id: deleted.ID},
		{name: "a reply to an anchored root", id: deletedReply.ID},
	} {
		comment := apitest.DeleteThreadComment(t, handler, test.id, "alice")
		if comment.Body != "" || comment.DeletedAt == nil {
			t.Fatalf("the deleted %s of a closed issue = %#v, want an empty body with the mark",
				test.name, comment)
		}
	}
}

func TestADeletedNewestReplyStillDecidesTheAsksTurn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The turn after a delete", "before")
	askID := testserver.OpenTurnAsk(t, handler, issue.Key, "Which auditor?")

	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Ask the second auditor.", "ask_id": askID,
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply on the ask: status=%d body=%s", replied.Code, replied.Body.String())
	}
	reply := apitest.DecodeBody[model.Comment](t, replied)
	if row := apitest.ReadInboxRow(t, handler, askID); row.WaitingOn != "agent" {
		t.Fatalf("the ask waits on %q after the human's reply, want agent", row.WaitingOn)
	}

	deleted := apitest.DeleteThreadComment(t, handler, reply.ID, "alice")
	if deleted.AskID == nil || *deleted.AskID != askID || deleted.Turn == nil {
		t.Fatalf("the deleted reply = %#v, want it still the ask's reply with its turn", deleted)
	}

	row := apitest.ReadInboxRow(t, handler, askID)
	if row.WaitingOn != "agent" {
		t.Fatalf("the ask waits on %q after its newest reply was deleted, want agent: the row still decides", row.WaitingOn)
	}
	if row.LastReply == nil || row.LastReply.Author.Kind != "user" {
		t.Fatalf("the ask's last reply = %#v, want the deleted reply's own row", row.LastReply)
	}
	if detail := apitest.ReadAskDetail(t, handler, askID); detail.WaitingOn != "agent" {
		t.Fatalf("the ask reads waiting_on %q, want agent", detail.WaitingOn)
	}
}
