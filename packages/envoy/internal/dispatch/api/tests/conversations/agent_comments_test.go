//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentCommentsPage struct {
	Items []struct {
		ID              string  `json:"id"`
		Body            string  `json:"body"`
		DirectSessionID *string `json:"direct_session_id"`
		SendRequestKey  *string `json:"send_request_key"`
		Unread          bool    `json:"unread"`
		Replies         []struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"replies"`
	} `json:"items"`
	Total int `json:"total"`
}

func (page agentCommentsPage) roots() []string {
	ids := make([]string, len(page.Items))
	for index, item := range page.Items {
		ids[index] = item.ID
	}
	return ids
}

func readAgentComments(t *testing.T, response *httptest.ResponseRecorder) agentCommentsPage {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the agent list: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	var page agentCommentsPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the agent list %s: %v", response.Body.String(), err)
	}
	return page
}

// TestTheAgentListFollowsTheSessionRule: GET /agents/{session_id}/comments, at both versions, lists
// the session's posts and no other session's to a person, and refuses the session's own token and
// a credential that proves no session 403 OAUTH_SCOPE_REQUIRED, with no text of a post.
func TestTheAgentListFollowsTheSessionRule(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	text := apitest.DirectText("S's direct post")
	post := rig.Post(t, "v1", apitest.DirectSession, text)
	rig.Post(t, "v1", apitest.StrangerSession, apitest.DirectText("T's direct post"))
	for _, version := range []string{"v1", "v2"} {
		list := "/api/" + version + "/agents/" + apitest.DirectSession + "/comments"
		apitest.RequireDirectRefusal(t, version+": S's own token", rig.AsSession(t, rig.SessionToken(apitest.DirectSession, true), http.MethodGet, list, nil),
			http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", text)
		apitest.RequireDirectRefusal(t, version+": a credential that proves no session", apitest.BearerRequest(t, rig.Handler, http.MethodGet, list+"?session="+apitest.DirectSession, nil),
			http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", text)
		if roots := readAgentComments(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, list, nil, "alice")).roots(); !slices.Equal(roots, []string{post}) {
			t.Errorf("%s: a person lists %v, want S's post %s alone", version, roots, post)
		}
	}
}

// TestTheAgentListShowsNoCommentTheCallerCannotRead: an issue's or a document's comment that
// mentions the session is listed under its own project's read rule: a token of another project
// and a person whose project list leaves the private project out list the public project's
// comment and none of the private project's, while its owner lists both. A list that checked the
// person scope alone lists the private comments to the restricted reader. The session's message
// list holds none of the three, to their owner either, since no message route wrote them.
func TestTheAgentListShowsNoCommentTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	const private = "PRIV"
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": private, "name": private}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", private, created.Code, created.Body.String())
	}
	privateIssue := apitest.CreatedIssue(t, "a private issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": private, "title": "A private issue", "force": true}, "alice")).Key
	privateDocument := testserver.CreateProjectDocument(t, rig.Handler, private, "Private notes", "# Private notes\n").ID
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(rig.Served).Events, private, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", private, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(rig.Served).Events, private, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", private, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
	mention := func(path, what string) (string, string) {
		text := apitest.DirectText(what)
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, rig.AnsweredComment(t, path, apitest.Mentioning(text, "session:"+apitest.DirectSession))).ID
		return id, text
	}
	public, publicText := mention("/api/v1/issues/"+rig.Issue+"/comments", "A public issue's comment to S")
	_, privateText := mention("/api/v1/issues/"+privateIssue+"/comments", "A private issue's comment to S")
	_, documentText := mention("/api/v1/artifacts/"+privateDocument+"/comments", "A private document's comment to S")
	hidden := []string{privateText, documentText}
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "REL reader", "projects": []string{"REL"}, "scopes": []string{model.ScopePerson}}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint alice's token of REL: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	readers := []struct {
		name string
		read func(path string) *httptest.ResponseRecorder
	}{
		{"a token of another project", func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
		}},
		{"a person the private project's list leaves out", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		}},
	}
	for _, version := range []string{"v1", "v2"} {
		for _, reader := range readers {
			list := reader.read("/api/" + version + "/agents/" + apitest.DirectSession + "/comments")
			if roots := readAgentComments(t, list).roots(); !slices.Contains(roots, public) {
				t.Errorf("%s: %s: the list %v lacks the public issue's comment %s", version, reader.name, roots, public)
			}
			for _, text := range hidden {
				if strings.Contains(list.Body.String(), text) {
					t.Errorf("%s: %s: the list holds a private comment: %s", version, reader.name, text)
				}
			}
		}
		owned := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/agents/"+apitest.DirectSession+"/comments", nil, "alice").Body.String()
		for _, text := range append(hidden, publicText) {
			if !strings.Contains(owned, text) {
				t.Errorf("%s: the private project's owner's list lacks %q", version, text)
			}
		}
		messages := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/agents/"+apitest.DirectSession+"/messages", nil, "alice")
		if messages.Code != http.StatusOK {
			t.Errorf("%s: the private project's owner's message list: status=%d body=%s, want 200", version, messages.Code, messages.Body.String())
		}
		for _, text := range append(hidden, publicText) {
			if strings.Contains(messages.Body.String(), text) {
				t.Errorf("%s: the private project's owner's message list holds %q, which a comment route wrote", version, text)
			}
		}
	}
}

// TestTheAgentListAnswersTodaysRowShape: a row of the agent list is a conversation as today's
// agent list answers one: the root post's own fields, the conversation's session among them, its
// replies, oldest first, whether the conversation holds a reply its reader has not read, and, to
// its author alone, the request key of the Send that stored it, which the live view matches a kept
// Send to its post by. Each version answers it.
func TestTheAgentListAnswersTodaysRowShape(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	key := uuid.NewString()
	text := apitest.DirectText("A keyed direct post")
	sent := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/"+apitest.DirectSession+"/comments",
		map[string]any{"body": text, "delivery": "steer"}, "alice", key)
	if sent.Code != http.StatusCreated {
		t.Fatalf("alice's keyed direct post: status=%d body=%s, want 201", sent.Code, sent.Body.String())
	}
	post := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	testserver.AwaitIntentsSettled(t, rig.Database, post)
	answer := "S answers the keyed post."
	if answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
		map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession), "attempt": 1, "body": answer}); answered.Code != http.StatusCreated {
		t.Fatalf("S's answer: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	for _, version := range []string{"v1", "v2"} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/agents/"+apitest.DirectSession+"/comments", nil, "alice")
		page := readAgentComments(t, response)
		if len(page.Items) != 1 {
			t.Fatalf("%s: the list holds %d conversations, want the one: %s", version, len(page.Items), response.Body.String())
		}
		row := page.Items[0]
		if row.ID != post || row.Body != text || row.DirectSessionID == nil || *row.DirectSessionID != apitest.DirectSession {
			t.Errorf("%s: the row is %s (%q) of %v, want %s (%q) of %s", version, row.ID, row.Body, row.DirectSessionID, post, text, apitest.DirectSession)
		}
		if row.SendRequestKey == nil || *row.SendRequestKey != key {
			t.Errorf("%s: the row's send_request_key is %v, want the key %s alice sent it under", version, row.SendRequestKey, key)
		}
		if len(row.Replies) != 1 || row.Replies[0].Body != answer || !row.Unread {
			t.Errorf("%s: the row's replies are %+v, unread %t, want S's answer, unread", version, row.Replies, row.Unread)
		}
		var raw struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("%s: decode the list: %v", version, err)
		}
		for _, member := range []string{"id", "issue_key", "artifact_id", "direct_session_id", "broadcast_id", "author", "body", "reply_to", "answers", "created_at", "mentions", "deliveries", "replies", "unread", "send_request_key"} {
			if _, held := raw.Items[0][member]; !held {
				t.Errorf("%s: the row holds no %s: %v", version, member, slices.Sorted(maps.Keys(raw.Items[0])))
			}
		}
		other := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/agents/"+apitest.DirectSession+"/comments", nil, "bob")
		if page := readAgentComments(t, other); len(page.Items) != 1 || page.Items[0].SendRequestKey != nil {
			t.Errorf("%s: another person's read of the list answers the send key: %s", version, other.Body.String())
		}
	}
}
