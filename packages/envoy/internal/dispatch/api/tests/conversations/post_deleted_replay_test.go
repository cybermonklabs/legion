//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestAKeyedRepeatAfterADeleteGivesThePostAsItStandsNow(t *testing.T) {
	t.Parallel()
	_, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Keyed repeats of deleted posts", "alpha bravo charlie")
	session := apitest.SessionActor()["id"].(string)
	seedMention := func(t *testing.T, commentID string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			with mention as (
				insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, 'session:' || $2, 'steer', $2)
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, 'session:' || $2, 1, 'steer', $2, 'pending')
		`, commentID, session); err != nil {
			t.Fatalf("seed the mention the session answers: %v", err)
		}
	}
	seedAttempt := func(t *testing.T, messageID string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state)
			values ($1, 1, 'steer', $2, 'pending')
		`, messageID, session); err != nil {
			t.Fatalf("seed the attempt the session answers: %v", err)
		}
	}

	rows := []struct {
		route string
		write func(t *testing.T, phrase string) (send func(key string) *httptest.ResponseRecorder, withdraw func(first *httptest.ResponseRecorder))
	}{
		{"PATCH /api/v2/comments/{id}", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Before the edit."}, "alice")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID,
						map[string]any{"body": "Edited, " + phrase + "."}, "alice", key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"PUT /api/v2/comments/{id}/state resolved", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Resolve me, " + phrase + "."}, "alice")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/comments/"+comment.ID+"/state", map[string]any{"state": "resolved"}, "alice", key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"PUT /api/v2/comments/{id}/state open", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Reopen me, " + phrase + "."}, "alice")
			if resolved := apitest.PutCommentState(t, handler, comment.ID, "resolved", "alice"); resolved.Code != http.StatusOK {
				t.Fatalf("resolve the thread before its reopen: status=%d body=%s", resolved.Code, resolved.Body.String())
			}
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/comments/"+comment.ID+"/state", map[string]any{"state": "open"}, "alice", key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"PUT /api/v2/comments/{id}/state accepted", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Accept me, " + phrase + ".", "anchor": map[string]any{"artifact": "spec", "quote": "alpha"},
				"suggestion": map[string]string{"replace_with": "omega"},
			}, "alice")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/comments/"+comment.ID+"/state", map[string]any{"state": "accepted"}, "alice", key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"PUT /api/v2/comments/{id}/state rejected", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Reject me, " + phrase + ".", "anchor": map[string]any{"artifact": "spec", "quote": "bravo"},
				"suggestion": map[string]string{"replace_with": "omega"},
			}, "alice")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/comments/"+comment.ID+"/state", map[string]any{"state": "rejected"}, "alice", key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"POST /api/v2/comments/{id}/replies", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Over to the session, " + phrase + "."}, "alice")
			seedMention(t, comment.ID)
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedSessionRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
						"actor": apitest.SessionActor(), "attempt": 1, "body": "Answered.", "reply_to_block": "b1",
					}, key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"POST /api/v2/comments/{id}/replies, an attempt already answered", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Over to the session again, " + phrase + "."}, "alice")
			seedMention(t, comment.ID)
			reply := map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "Answered.", "reply_to_block": "b1"}
			if answered := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", reply); answered.Code != http.StatusCreated {
				t.Fatalf("the session answers the attempt: status=%d body=%s", answered.Code, answered.Body.String())
			}
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedSessionRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", reply, key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
				}
		}},
		{"PATCH /api/v2/messages/{id}", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Before the edit."}, "alice")
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v2/messages/"+message.ID,
						map[string]any{"body": "Edited, " + phrase + "."}, "alice", key)
				}, func(*httptest.ResponseRecorder) {
					apitest.DeleteIssueMessage(t, handler, message.ID, "alice")
				}
		}},
		{"POST /api/v2/messages/{id}/replies", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Over to the session."}, "alice")
			seedAttempt(t, message.ID)
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedSessionRequest(t, handler, http.MethodPost, "/api/v2/messages/"+message.ID+"/replies", map[string]any{
						"actor": apitest.SessionActor(), "attempt": 1, "body": "Answered, " + phrase + ".",
					}, key)
				}, func(first *httptest.ResponseRecorder) {
					apitest.DeleteIssueMessage(t, handler, apitest.DecodeBody[replyResponse](t, first).ID, "")
				}
		}},
		{"POST /api/v2/messages/{id}/replies, a duplicate", func(t *testing.T, phrase string) (func(string) *httptest.ResponseRecorder, func(*httptest.ResponseRecorder)) {
			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Over to the session again."}, "alice")
			seedAttempt(t, message.ID)
			reply := map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "Answered again, " + phrase + "."}
			if answered := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/messages/"+message.ID+"/replies", reply); answered.Code != http.StatusCreated {
				t.Fatalf("the session answers the attempt: status=%d body=%s", answered.Code, answered.Body.String())
			}
			return func(key string) *httptest.ResponseRecorder {
					return apitest.KeyedSessionRequest(t, handler, http.MethodPost, "/api/v2/messages/"+message.ID+"/replies", reply, key)
				}, func(first *httptest.ResponseRecorder) {
					apitest.DeleteIssueMessage(t, handler, apitest.DecodeBody[replyResponse](t, first).ID, "")
				}
		}},
	}
	for index, row := range rows {
		t.Run(row.route, func(t *testing.T) {
			phrase := "zarquonkeyedrepeat" + string(rune('a'+index))
			key := "repeat-after-delete-" + string(rune('a'+index))
			send, withdraw := row.write(t, phrase)
			first := send(key)
			if first.Code < 200 || first.Code > 299 || !strings.Contains(first.Body.String(), phrase) {
				t.Fatalf("the first write: status=%d body=%s, want a success holding %q, so this row can fail",
					first.Code, first.Body.String(), phrase)
			}

			withdraw(first)

			again := send(key)
			if again.Code != first.Code || again.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the repeat: status=%d %s=%q body=%s, want the first answer's %d, replayed",
					again.Code, contracts.IdempotencyReplayedHeader, again.Header().Get(contracts.IdempotencyReplayedHeader),
					again.Body.String(), first.Code)
			}
			if strings.Contains(again.Body.String(), phrase) {
				t.Fatalf("the repeat after the delete gives the deleted text %q: %s", phrase, again.Body.String())
			}
			var firstMembers, againMembers map[string]json.RawMessage
			if err := json.Unmarshal(first.Body.Bytes(), &firstMembers); err != nil {
				t.Fatalf("decode the first answer: %v", err)
			}
			if err := json.Unmarshal(again.Body.Bytes(), &againMembers); err != nil {
				t.Fatalf("decode the repeat: %v", err)
			}
			if string(againMembers["id"]) != string(firstMembers["id"]) {
				t.Fatalf("the repeat answers post %s, want %s, the one the first answer named", againMembers["id"], firstMembers["id"])
			}
			for _, name := range core.ReplayKeptMembersForTest {
				if value, carried := firstMembers[name]; carried && string(againMembers[name]) != string(value) {
					t.Fatalf("the repeat's %s = %s, want the first answer's %s", name, againMembers[name], value)
				}
			}
			if !strings.Contains(again.Body.String(), `"deleted_at":"`) {
				t.Fatalf("the repeat carries no delete mark, so it is not the post as it stands: %s", again.Body.String())
			}
		})
	}
}
