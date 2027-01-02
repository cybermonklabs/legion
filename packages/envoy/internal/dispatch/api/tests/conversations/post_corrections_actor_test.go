//go:build testhooks

package conversations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestAPersonsOwnTokenCorrectsTheirOwnPostAndNobodyElses(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TOK", "A person's token corrects", "before")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, []string{model.ScopePerson})

	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "alice's first comment body"}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "alice's first message body"}, "alice")
	strangerComment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "bob's comment body"}, "bob")
	strangerMessage := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "bob's message body"}, "bob")

	editedComment := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID,
		map[string]any{"body": "alice's second comment body", "words_revision": nil}, token.Token)
	if editedComment.Code != http.StatusOK {
		t.Fatalf("alice's token edits her own comment: status=%d body=%s, want 200",
			editedComment.Code, editedComment.Body.String())
	}
	if updated := apitest.DecodeBody[model.Comment](t, editedComment); updated.Body != "alice's second comment body" || updated.EditedAt == nil {
		t.Fatalf("the edited comment = %#v, want her new body and edited_at", updated)
	}

	editedMessage := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v2/messages/"+message.ID,
		map[string]any{"body": "alice's second message body"}, token.Token)
	if editedMessage.Code != http.StatusOK {
		t.Fatalf("alice's token edits her own message: status=%d body=%s, want 200",
			editedMessage.Code, editedMessage.Body.String())
	}
	if updated := apitest.DecodeBody[model.Message](t, editedMessage); updated.Body != "alice's second message body" || updated.EditedAt == nil {
		t.Fatalf("the edited message = %#v, want her new body and edited_at", updated)
	}

	for _, refusal := range []struct {
		name   string
		method string
		path   string
		body   map[string]any
	}{
		{"edit bob's comment", http.MethodPatch, "/api/v2/comments/" + strangerComment.ID, map[string]any{"body": "her edit of his comment", "words_revision": nil}},
		{"delete bob's comment", http.MethodDelete, "/api/v2/comments/" + strangerComment.ID, map[string]any{}},
		{"edit bob's message", http.MethodPatch, "/api/v2/messages/" + strangerMessage.ID, map[string]any{"body": "her edit of his message"}},
		{"delete bob's message", http.MethodDelete, "/api/v2/messages/" + strangerMessage.ID, map[string]any{}},
	} {
		response := apitest.AgentRequest(t, handler, refusal.method, refusal.path, refusal.body, token.Token)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"NOT_AUTHOR"`) {
			t.Fatalf("alice's token %s: status=%d body=%s, want 403 NOT_AUTHOR",
				refusal.name, response.Code, response.Body.String())
		}
	}

	named := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID, map[string]any{
		"body": "her agent's edit, as itself", "words_revision": nil, "actor": map[string]any{"kind": "session", "id": apitest.ActingSession},
	}, token.Token)
	if named.Code != http.StatusForbidden || !strings.Contains(named.Body.String(), `"code":"NOT_AUTHOR"`) {
		t.Fatalf("alice's token edits her comment as a session it names: status=%d body=%s, want 403 NOT_AUTHOR",
			named.Code, named.Body.String())
	}

	deletedComment := apitest.AgentRequest(t, handler, http.MethodDelete, "/api/v2/comments/"+comment.ID+"?session="+apitest.ActingSession, map[string]any{}, token.Token)
	if deletedComment.Code != http.StatusOK {
		t.Fatalf("alice's token deletes her own comment: status=%d body=%s, want 200",
			deletedComment.Code, deletedComment.Body.String())
	}
	withdrawnComment := apitest.DecodeBody[model.Comment](t, deletedComment)
	if withdrawnComment.Body != "" || withdrawnComment.DeletedAt == nil {
		t.Fatalf("the deleted comment = %#v, want the mark and no body", withdrawnComment)
	}
	requireDeletedByAlicesToken(t, "comment", withdrawnComment.DeletedBy, token)

	deletedMessage := apitest.AgentRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+message.ID+"?session="+apitest.ActingSession, map[string]any{}, token.Token)
	if deletedMessage.Code != http.StatusOK {
		t.Fatalf("alice's token deletes her own message: status=%d body=%s, want 200",
			deletedMessage.Code, deletedMessage.Body.String())
	}
	withdrawnMessage := apitest.DecodeBody[model.Message](t, deletedMessage)
	if withdrawnMessage.Body != "" || withdrawnMessage.DeletedAt == nil {
		t.Fatalf("the deleted message = %#v, want the mark and no body", withdrawnMessage)
	}
	requireDeletedByAlicesToken(t, "message", withdrawnMessage.DeletedBy, token)
}

func requireDeletedByAlicesToken(t *testing.T, kind string, deletedBy *model.Actor, token apitest.AgentTokenResponse) {
	t.Helper()
	if deletedBy == nil || deletedBy.Kind != "user" || deletedBy.ID != "alice" {
		t.Fatalf("the deleted %s was deleted by %#v, want alice herself", kind, deletedBy)
	}
	apitest.RequireActingToken(t, "the deleted "+kind+"'s deleted_by", deletedBy.Act, apitest.ActingSession, token, model.ScopePerson)
}
