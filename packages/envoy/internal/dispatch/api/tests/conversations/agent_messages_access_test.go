//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func makeVaultPrivateBesideItsAgent(t *testing.T, handler http.Handler, deps core.Deps) {
	t.Helper()
	testserver.MakeMessageProjectPrivate(t, deps)
	apitest.CreateInteractionIssue(t, handler, "OPEN", "Public review", "Review in the open.")
	apitest.SeedExec(t, deps.Store, "the marker of the filled session projects", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, deps.Store, "take s1 out of VAULT", `delete from session_projects where session_id = 's1'`)
	apitest.SeedExec(t, deps.Store, "place s1 in OPEN", `insert into session_projects (session_id, project_key) values ('s1', 'OPEN')`)
	apitest.SeedExec(t, deps.Store, "the listener's list of s1's projects", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"s1","projects":["OPEN"]}]', now(), now() + interval '1 hour')`)
}

func TestAgentMessageListRespectsIssueVisibility(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	testserver.SeedMember(t, database, deps, "bob", "full", "")

	targeted := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "The first draft", "target": "session:s1", "delivery": "btw",
	}, "alice")
	delivered := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "The second draft", "target": "session:s1", "delivery": "btw",
	}, "alice")
	testserver.AwaitIntentsSettled(t, database, targeted.ID, delivered.ID)
	apitest.SeedExec(t, database, "a mention-only root", `delete from comment_deliveries where comment_id = $1`, targeted.ID)
	apitest.SeedExec(t, database, "a mention-only root is a message that was carried with no attempt", `update comments set moved = true where id = $1`, targeted.ID)
	apitest.SeedExec(t, database, "a delivery-only root", `delete from comment_mentions where comment_id = $1`, delivered.ID)
	apitest.SeedExec(t, database, "the delivery-only root sorts first", `update comments set created_at = now() - interval '1 hour' where id = $1`, targeted.ID)
	makeVaultPrivateBesideItsAgent(t, handler, deps)

	for _, login := range []string{"alice", "bob"} {
		t.Run(login, func(t *testing.T) {
			var want, pageTwo []string
			if login == "alice" {
				want, pageTwo = []string{delivered.ID, targeted.ID}, []string{targeted.ID}
			}
			assertAgentMessageList(t, handler, login, want)
			assertAgentMessagePage(t, handler, login, "", len(want), want)
			assertAgentMessagePage(t, handler, login, "?limit=1&offset=1", len(want), pageTwo)
		})
	}
}

func TestAgentMessageListKeepsDirectConversationsWithPrivateProjects(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	apitest.CreateInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	testserver.SeedMember(t, deps.Store, deps, "bob", "full", "")
	response := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "A direct message", "delivery": "btw"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("send direct message: %d %s", response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[model.Message](t, response).ID

	assertAgentMessageList(t, handler, "bob", []string{id})
	makeVaultPrivateBesideItsAgent(t, handler, deps)
	for _, login := range []string{"alice", "bob"} {
		assertAgentMessageList(t, handler, login, []string{id})
		assertAgentMessagePage(t, handler, login, "?limit=1", 1, []string{id})
	}

	apitest.SeedExec(t, deps.Store, "tie s1 to alice after bob", `insert into session_owners (session_id, login) values ('s1', 'alice')`)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint the session owner's token",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens",
			map[string]any{"name": "session owner", "projects": []string{"VAULT"}, "scopes": []string{model.ScopePerson}}, "alice"), http.StatusCreated))
	v1 := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages?session=s1", nil, token.Token)
	if v1.Code != http.StatusOK {
		t.Fatalf("v1 as the session owner's token: %d %s", v1.Code, v1.Body.String())
	}
	if rows := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, v1); len(rows) != 1 || rows[0].Message.ID != id {
		t.Errorf("v1 hid the session owner's direct message: %s", v1.Body.String())
	}
	v2 := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/agents/s1/messages?session=s1", nil, token.Token)
	if v2.Code != http.StatusOK {
		t.Fatalf("v2 as the session owner's token: %d %s", v2.Code, v2.Body.String())
	}
	if read := apitest.DecodeBody[core.PageForTest[conversations.AgentMessageV2ForTest]](t, v2); read.Total != 1 || len(read.Items) != 1 || read.Items[0].ID != id {
		t.Errorf("v2 hid the session owner's direct message: %s", v2.Body.String())
	}
}

func TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	testserver.SeedMember(t, deps.Store, deps, "bob", "full", "")
	apitest.CreateInteractionIssue(t, handler, "YARD", "Yard review", "Review the yard.")
	apitest.SeedExec(t, deps.Store, "a session that works for the public project", `insert into session_projects (session_id, project_key) values ('s1', 'YARD')`)
	apitest.SeedExec(t, deps.Store, "its person, who reads no private project", `insert into session_owners (session_id, login) values ('s1', 'carol')`)
	apitest.SeedExec(t, deps.Store, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	var issueRoots []string
	for _, login := range []string{"bob", "alice"} {
		root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "An issue update from " + login, "target": "session:s1", "delivery": "btw",
		}, login)
		issueRoots = append(issueRoots, root.ID)
	}
	for _, id := range issueRoots {
		if response := apitest.ReplyTo(t, handler, id, "Seen."); response.Code != http.StatusCreated {
			t.Fatalf("reply to the issue message: %d %s", response.Code, response.Body.String())
		}
	}
	apitest.SeedExec(t, deps.Store, "no record that the session worked in the private project", `delete from session_projects where session_id = 's1' and project_key = 'VAULT'`)
	testserver.MakeMessageProjectPrivate(t, deps)
	t.Run("issue replies alone", func(t *testing.T) {
		assertAgentMessagePage(t, handler, "alice", "", 2, []string{issueRoots[1], issueRoots[0]})
		assertAgentMessagePage(t, handler, "bob", "", 0, nil)
		for _, login := range []string{"alice", "bob"} {
			assertAgentUnreadCount(t, handler, login, 0)
			assertAgentMessagePage(t, handler, login, "?unread=true", 0, nil)
		}
	})

	roots := map[string]string{}
	for _, login := range []string{"alice", "bob"} {
		response := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Please check the server.", "delivery": "btw"}, login)
		if response.Code != http.StatusCreated {
			t.Fatalf("send as %s: %d %s", login, response.Code, response.Body.String())
		}
		root := apitest.DecodeBody[model.Message](t, response)
		roots[login] = root.ID
		apitest.SeedExec(t, deps.Store, "the session's reply to "+login, `
			insert into comments (direct_session_id, reply_to, answers, author, body)
			select direct_session_id, id, id, '{"kind":"session","id":"s1"}'::jsonb, $2::text from comments where id = $1`,
			root.ID, "The server is ready.")
	}

	t.Run("with direct replies", func(t *testing.T) {
		for login := range roots {
			assertAgentUnreadCount(t, handler, login, 1)
		}
		for login, rootID := range roots {
			assertAgentMessagePage(t, handler, login, "?unread=true", 1, []string{rootID})
		}
	})
	apitest.SeedExec(t, deps.Store, "the session worked in the private project", `insert into session_projects (session_id, project_key) values ('s1', 'VAULT')`)
	t.Run("with an agent of the private project", func(t *testing.T) {
		assertAgentMessagePage(t, handler, "alice", "?unread=true", 1, []string{roots["alice"]})
		assertAgentMessagePage(t, handler, "bob", "?unread=true", 0, nil)
	})
}

func assertAgentUnreadCount(t *testing.T, handler http.Handler, login string, want int) {
	t.Helper()
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path, login, answer.Code, answer.Body.String())
		}
		return answer
	}
	states := apitest.DecodeBody[inbox.UserAgentStatesForTest](t, get("/api/v1/me/agents/state"))
	if got := states["s1"].UnreadReplies; got != want {
		t.Errorf("agent state as %s: unread %d, want %d", login, got, want)
	}
	mark := apitest.DecodeBody[inbox.MarkV2ForTest](t, get("/api/v2/me/marks/agent/s1"))
	if mark.UnreadReplies == nil || *mark.UnreadReplies != want {
		t.Errorf("agent mark as %s: want unread %d, got %+v", login, want, mark)
	}
	for _, state := range []string{"unread", "inbox"} {
		query := "?kind=agent&limit=1&state=" + state
		v1 := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, get("/api/v1/me/replies"+query))
		if v1.Total != want || len(v1.Rows) != want {
			t.Errorf("v1 %s as %s: %d rows, total %d, want %d", state, login, len(v1.Rows), v1.Total, want)
		}
		v2 := apitest.DecodeBody[inbox.MyThreadsV2ForTest](t, get("/api/v2/me/threads"+query))
		if v2.Total == nil || *v2.Total != want || len(v2.Items) != want {
			t.Errorf("v2 %s as %s: %d rows, want %d rows and total %d", state, login, len(v2.Items), want, want)
		}
	}
}

func assertAgentMessageList(t *testing.T, handler http.Handler, login string, want []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("v1 as %s: %d %s", login, response.Code, response.Body.String())
	}
	reads := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, response)
	ids := make([]string, 0, len(reads))
	for _, read := range reads {
		ids = append(ids, read.Message.ID)
	}
	if reads == nil || !slices.Equal(ids, want) {
		t.Errorf("v1 as %s: got %v (null: %t), want %v", login, ids, reads == nil, want)
	}
}

func assertAgentMessagePage(t *testing.T, handler http.Handler, login, query string, total int, want []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/s1/messages"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("v2%s as %s: %d %s", query, login, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[core.PageForTest[conversations.AgentMessageV2ForTest]](t, response)
	ids := make([]string, 0, len(read.Items))
	for _, item := range read.Items {
		ids = append(ids, item.ID)
	}
	if read.Items == nil || !slices.Equal(ids, want) || read.Total != total {
		t.Errorf("v2%s as %s: got %v (null: %t), total %d; want %v, total %d", query, login, ids, read.Items == nil, read.Total, want, total)
	}
}

func TestAgentReadsKeepTheVisibilitySnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			probe := &apitest.HoldConversationStatement{Prefix: conversations.AgentCommentRootsForTest}
			handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store:    &store.Store{Pool: storetest.Traced(t, database.Pool, probe, nil)},
				Identity: apitest.HeaderIdentity(database),
			})
			deps.Store = database
			issue := apitest.CreateInteractionIssue(t, handler, "VAULT", "Snapshot review", "Read only the visible draft.")
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			const early, late = "Public draft", "Private draft"
			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
				"body": early, "target": "session:s1", "delivery": "btw",
			}, "bob")
			before := func() {
				testserver.MakeMessageProjectPrivate(t, deps)
				apitest.SeedExec(t, database, "posts written after the project became private", `
					with reply as (
						insert into comments (issue_key, author, body, reply_to, answers)
						select issue_key, '{"kind":"session","id":"s1"}'::jsonb, $2::text, id, id from comments where id = $1
					), root as (
						insert into comments (issue_key, author, body, moved)
						values ($3, '{"kind":"user","id":"alice"}', $2, true)
						returning id
					)
					insert into comment_mentions (comment_id, target, delivery)
					select id, 'session:s1', 'btw' from root
				`, message.ID, late, issue.Key)
				apitest.SeedExec(t, database, "late delivery and request key on Bob's existing post", `
					with delivery as (
						insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
						values ($1, 'session:s1', 2, 'btw', 's1', 'sent')
						returning comment_id
					)
					insert into comment_send_request_keys (comment_id, send_request_key)
					select comment_id, 'late-request-key' from delivery
				`, message.ID)
			}
			probe.Before.Store(&before)
			path := "/api/" + version + "/agents/s1/messages"
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			if probe.Before.Load() != nil {
				t.Fatal("the read never reached the statement that releases the private write")
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("read as Bob: %d %s", answer.Code, answer.Body.String())
			}
			var root conversations.AgentConversationMessageForTest
			switch version {
			case "v1":
				rows := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, answer)
				if len(rows) != 1 || rows[0].Message.ID != message.ID || len(rows[0].Replies) != 0 {
					t.Fatalf("v1 exposed a row or reply written after the visibility read: %s", answer.Body.String())
				}
				root = rows[0].Message
			case "v2":
				read := apitest.DecodeBody[core.PageForTest[conversations.AgentMessageV2ForTest]](t, answer)
				if read.Total != 1 || len(read.Items) != 1 || read.Items[0].ID != message.ID || len(read.Items[0].Replies) != 0 {
					t.Fatalf("v2 exposed a row, count, or reply written after the visibility read: %s", answer.Body.String())
				}
				root = conversations.AgentMessageV2AgentConversationMessageForTest(&read.Items[0])
			}
			if len(root.Deliveries) != len(message.Deliveries) || slices.ContainsFunc(root.Deliveries, func(delivery model.MessageDelivery) bool {
				return delivery.Attempt == 2
			}) {
				t.Errorf("the delivery list included a late attempt or lost an existing one: %s", answer.Body.String())
			}
			if root.SendRequestKey != nil {
				t.Errorf("the read included the late request key %q", *root.SendRequestKey)
			}
		})
	}
}
