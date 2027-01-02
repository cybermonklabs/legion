//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/dispatchops/follows"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProvedSessionFollowerWritesRefuseAnotherSessionBeforeKeys(t *testing.T) {
	t.Parallel()
	envoyURL, listener := testserver.NewFakeListener(t, nil, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: envoyURL, Register: apptest.RegisterModules})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Follower caller boundary", "# Spec")
	askID := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asker", "Ship it?")
	comment := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A thread to follow.",
	}, apitest.BrokerTestPerson)
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[conversationkit.CommentWriteResponseForTest](t, comment).ID
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Follower notes", "# Notes")
	const sessionA, sessionB = "session-follower-a", "session-follower-b"
	callerA, callerB := testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t)
	answerA, answerB := apitest.LiveNamedToken(callerA.Jkt), apitest.LiveNamedToken(callerB.Jkt)
	answerA.Session, answerB.Session = sessionA, sessionB
	rig.Broker.Says("follower-a", answerA)
	rig.Broker.Says("follower-b", answerB)
	contract := testserver.NewTourContract(t)
	pathPattern := strings.NewReplacer(askID, "{id}", commentID, "{id}", document.ID, "{id}", issue.Key, "{key}", sessionB, "{session_id}")
	for _, route := range []struct {
		name, method, target, event, code string
		status                            int
	}{
		{"ask-v1-follow", http.MethodPut, "/api/v1/asks/" + askID + "/followers/" + sessionB, "ask.follower_added", "FOLLOWER_FORBIDDEN", http.StatusNoContent},
		{"ask-v1-unfollow", http.MethodDelete, "/api/v1/asks/" + askID + "/followers/" + sessionB, "ask.follower_removed", "FOLLOWER_FORBIDDEN", http.StatusNoContent},
		{"ask-v2-follow", http.MethodPut, "/api/v2/asks/" + askID + "/followers/" + sessionB, "ask.follower_added", "FOLLOWER_FORBIDDEN", http.StatusOK},
		{"ask-v2-unfollow", http.MethodDelete, "/api/v2/asks/" + askID + "/followers/" + sessionB, "ask.follower_removed", "FOLLOWER_FORBIDDEN", http.StatusNoContent},
		{"thread-v1-follow", http.MethodPut, "/api/v1/comments/" + commentID + "/followers/" + sessionB, "thread.follower_added", "FOLLOWER_FORBIDDEN", http.StatusNoContent},
		{"thread-v1-unfollow", http.MethodDelete, "/api/v1/comments/" + commentID + "/followers/" + sessionB, "thread.follower_removed", "FOLLOWER_FORBIDDEN", http.StatusNoContent},
		{"thread-v2-follow", http.MethodPut, "/api/v2/comments/" + commentID + "/followers/" + sessionB, "thread.follower_added", "FOLLOWER_FORBIDDEN", http.StatusOK},
		{"thread-v2-unfollow", http.MethodDelete, "/api/v2/comments/" + commentID + "/followers/" + sessionB, "thread.follower_removed", "FOLLOWER_FORBIDDEN", http.StatusNoContent},
		{"issue-v2-unsubscribe", http.MethodDelete, "/api/v2/issues/" + issue.Key + "/subscribers/" + sessionB, "subscription.remove_requested", "OAUTH_SCOPE_REQUIRED", http.StatusAccepted},
		{"document-v2-unsubscribe", http.MethodDelete, "/api/v2/artifacts/" + document.ID + "/subscribers/" + sessionB, "subscription.remove_requested", "OAUTH_SCOPE_REQUIRED", http.StatusAccepted},
		{"ask-following", http.MethodPut, "/api/v2/follows/" + sessionB + "/" + askID, "ask.follower_added", "ACTOR_SESSION_MISMATCH", http.StatusOK},
		{"ask-stopped", http.MethodPut, "/api/v2/follows/" + sessionB + "/" + askID, "ask.follower_removed", "ACTOR_SESSION_MISMATCH", http.StatusOK},
		{"comment-following", http.MethodPut, "/api/v2/follows/" + sessionB + "/" + commentID, "thread.follower_added", "ACTOR_SESSION_MISMATCH", http.StatusOK},
		{"comment-stopped", http.MethodPut, "/api/v2/follows/" + sessionB + "/" + commentID, "thread.follower_removed", "ACTOR_SESSION_MISMATCH", http.StatusOK},
		{"issue-stopped", http.MethodPut, "/api/v2/follows/" + sessionB + "/" + issue.Key, "subscription.remove_requested", "ACTOR_SESSION_MISMATCH", http.StatusAccepted},
		{"artifact-stopped", http.MethodPut, "/api/v2/follows/" + sessionB + "/" + document.ID, "subscription.remove_requested", "ACTOR_SESSION_MISMATCH", http.StatusAccepted},
	} {
		t.Run(route.name, func(t *testing.T) {
			listener.Mu.Lock()
			listener.Interests[sessionB] = []string{
				contracts.LegacyDispatchIssueSubject(issue.Key, ">"),
				contracts.DispatchDocumentSubject(document.Project, document.Slug, ">"),
			}
			listener.Mu.Unlock()
			keyed := strings.HasPrefix(route.target, "/api/v2/")
			body := map[string]any{"actor": map[string]string{"kind": "session", "id": sessionB}}
			kind, state, _ := strings.Cut(route.name, "-")
			follow := strings.HasPrefix(route.target, "/api/v2/follows/")
			if follow {
				body["kind"], body["state"] = kind, state
			}
			var declared core.ApiRouteForTest
			if keyed && !follow {
				declared = testserver.TableRoute(t, route.method+" "+pathPattern.Replace(route.target))
			}
			send := func(caller *testserver.BrokerCaller, token, key string) *httptest.ResponseRecorder {
				t.Helper()
				request := caller.Presenting(t, route.method, route.target, token, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := rig.Serve(request)
				if keyed && !follow {
					contract.HoldStatusOrDefault(t, declared, response)
				}
				return response
			}
			events := func() int64 {
				return apitest.CountRows(t, rig.Database, `
					select count(*) from events
					where type = $1 and payload->>'session_id' = $2
					  and actor->>'kind' = 'session' and actor->>'id' = $2
				`, route.event, sessionB)
			}
			refused := func(when string, response *httptest.ResponseRecorder) {
				t.Helper()
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusForbidden || refusal.Code != route.code {
					t.Errorf("%s: status=%d body=%s, want 403 %s", when, response.Code, response.Body.String(), route.code)
				}
				if echo, replay := response.Header().Get(contracts.IdempotencyKeyHeader), response.Header().Get(contracts.IdempotencyReplayedHeader); echo != "" || replay != "" {
					t.Errorf("%s: key=%q replay=%q, want no key or replay header", when, echo, replay)
				}
			}
			before := events()
			freshKey := route.name + "-fresh"
			refused("another proved session with a fresh key", send(callerA, "follower-a", freshKey))
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, freshKey); rows != 0 {
				t.Errorf("another proved session's fresh key stored %d rows, want none", rows)
			}
			if after := events(); after != before {
				t.Errorf("the fresh-key refusal left %d matching events, want %d", after, before)
			}

			heldKey := route.name + "-held"
			wantRows, wantEcho := int64(0), ""
			if keyed {
				wantRows, wantEcho = 1, heldKey
			}
			success := send(callerB, "follower-b", heldKey)
			if success.Code != route.status || apitest.Replayed(success) || success.Header().Get(contracts.IdempotencyKeyHeader) != wantEcho {
				t.Fatalf("the path's proved session: status=%d headers=%v body=%s, want a new %d answer with key %q",
					success.Code, success.Header(), success.Body.String(), route.status, wantEcho)
			}
			if rows := apitest.CountRows(t, rig.Database, `
				select count(*) from request_keys where login = $1 and idempotency_key = $2 and status = $3
			`, apitest.BrokerTestPerson, heldKey, route.status); rows != wantRows {
				t.Fatalf("the path's session stored %d successful keys for its owner, want %d", rows, wantRows)
			}
			if after := events(); after != before+1 {
				t.Fatalf("the path's session left %d matching events, want %d", after, before+1)
			}
			switch {
			case follow:
				if answer := apitest.DecodeBody[follows.FollowAnswer](t, success); answer.Agent != sessionB || answer.Node.Kind != kind {
					t.Fatalf("the saved success = %+v, want the path's agent and a %s", answer, kind)
				}
			case route.status == http.StatusOK:
				if follower := apitest.DecodeBody[model.AskFollower](t, success); follower.SessionID != sessionB || strings.HasPrefix(route.name, "ask-") && follower.Since.IsZero() {
					t.Fatalf("the saved success = %+v, want the path's persisted follower", follower)
				}
			case route.status == http.StatusAccepted:
				apitest.DecodeBody[conversationkit.UnsubscribeAnswer](t, success)
			}
			wrong := send(callerA, "follower-a", heldKey)
			refused("another proved session with its owner's held key", wrong)
			if success.Body.Len() > 0 && wrong.Body.String() == success.Body.String() {
				t.Error("another proved session received the saved success body")
			}
			if after := events(); after != before+1 {
				t.Errorf("the held-key refusal left %d matching events, want %d", after, before+1)
			}
			if !keyed {
				return
			}
			again := send(callerB, "follower-b", heldKey)
			if again.Code != success.Code || !apitest.Replayed(again) || again.Body.String() != success.Body.String() {
				t.Errorf("the admitted session's saved success changed: status=%d replay=%t body=%s, want %d %s",
					again.Code, apitest.Replayed(again), again.Body.String(), success.Code, success.Body.String())
			}
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, heldKey); rows != 1 {
				t.Errorf("the held key has %d rows, want only the admitted session's answer", rows)
			}
		})
	}
}

func TestFollowerCallerRulePreservesActorBoundaries(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Follower actor boundary", "# Spec")
	askID := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asker", "Ship it?")
	const session = "session-follower"
	caller := testserver.NewBrokerCaller(t)
	narrow, person := apitest.LiveNamedToken(caller.Jkt), apitest.PersonScopedTokenAnswer(caller.Jkt)
	narrow.Session, person.Session = session, "session-person"
	rig.Broker.Says("follower", narrow)
	rig.Broker.Says("person-follower", person)
	for _, tc := range []struct {
		name, token, path, named, code string
		status                         int
		stored                         bool
	}{
		{"own-session", "follower", session, "", "", http.StatusOK, true},
		{"trimmed-path", "follower", "%20" + session + "%20", "", "", http.StatusOK, true},
		{"own-session-body-mismatch", "follower", session, "session-other", "ACTOR_SESSION_MISMATCH", http.StatusForbidden, true},
		{"person-other-session", "person-follower", session, "session-person", "", http.StatusOK, true},
		{"unproved-own-body", "agent-token", session, session, "", http.StatusOK, true},
		{"unproved-other-body", "agent-token", session, "session-other", "FOLLOWER_FORBIDDEN", http.StatusForbidden, false},
		{"unproved-missing-body-actor", "agent-token", session, "", "ACTOR_KIND", http.StatusBadRequest, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{}
			if tc.named != "" {
				body["actor"] = map[string]string{"kind": "session", "id": tc.named}
			}
			target := "/api/v2/asks/" + askID + "/followers/" + tc.path
			send := func() *httptest.ResponseRecorder {
				var request *http.Request
				if tc.token == "agent-token" {
					request = apitest.BrokerRequest(t, http.MethodPut, target, body, "Bearer agent-token", "")
				} else {
					request = caller.Presenting(t, http.MethodPut, target, tc.token, body)
				}
				request.Header.Set(contracts.IdempotencyKeyHeader, tc.name)
				return rig.Serve(request)
			}
			response := send()
			if response.Code != tc.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), tc.status)
			}
			if tc.code != "" {
				if code, _ := testserver.RefusalOf(t, response); code != tc.code {
					t.Fatalf("refusal=%s body=%s, want %s", code, response.Body.String(), tc.code)
				}
			} else if follower := apitest.DecodeBody[model.AskFollower](t, response); follower.SessionID != session {
				t.Fatalf("answered follower=%+v, want %s", follower, session)
			}
			wantRows, wantEcho := int64(0), ""
			if tc.stored {
				wantRows, wantEcho = 1, tc.name
			}
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, tc.name); rows != wantRows {
				t.Errorf("stored %d keys, want %d", rows, wantRows)
			}
			if echo := response.Header().Get(contracts.IdempotencyKeyHeader); echo != wantEcho {
				t.Errorf("key=%q, want %q", echo, wantEcho)
			}
			if tc.name == "own-session-body-mismatch" {
				again := send()
				if again.Code != response.Code || !apitest.Replayed(again) || again.Body.String() != response.Body.String() {
					t.Errorf("the handler's value refusal was not kept: status=%d replay=%t body=%s",
						again.Code, apitest.Replayed(again), again.Body.String())
				}
			}
		})
	}
}

func TestSubscriptionCallerRuleKeepsIssueVisibilityBeforeSessionRefusal(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Hidden subscription", "# Spec")
	apitest.SeedExec(t, rig.Database, "make the subscription's project private",
		`update projects set owner = 'alice', visibility = 'private' where key = $1`, apitest.BrokerTestProject)
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Session = "bob", "session-reader"
	answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
	rig.Broker.Says("hidden-subscription-reader", answer)
	body := map[string]any{"actor": map[string]string{"kind": "session", "id": "session-other"}}
	target := "/api/v2/issues/" + issue.Key + "/subscribers/session-other"
	request := caller.Presenting(t, http.MethodDelete, target, "hidden-subscription-reader", body)
	request.Header.Set(contracts.IdempotencyKeyHeader, "v2-hidden-subscription")
	response := rig.Serve(request)
	if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "ISSUE_NOT_FOUND" {
		t.Fatalf("status=%d body=%s, want 404 ISSUE_NOT_FOUND before session refusal", response.Code, response.Body.String())
	}
	if echo := response.Header().Get(contracts.IdempotencyKeyHeader); echo != "" {
		t.Errorf("the visibility refusal echoed key %q", echo)
	}
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, "v2-hidden-subscription"); rows != 0 {
		t.Errorf("the visibility refusal stored %d keys, want none", rows)
	}
}

func TestEveryoneWhoWritesToAnAskFollowsIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Followers", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "s1", "Ship it?")
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s1" {
		t.Fatalf("followers after open = %v, want [s1]", got)
	}

	apitest.ReplyToAskAs(t, handler, issue.Key, askID, "s2", "I would hold.")
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s1,s2" {
		t.Fatalf("followers after s2 reply = %v, want [s1 s2]", got)
	}

	human := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Hold for now.", "ask_id": askID,
	}, "alice")
	if human.Code != http.StatusCreated {
		t.Fatalf("human reply: status=%d body=%s", human.Code, human.Body.String())
	}
	apitest.ReplyToAskAs(t, handler, issue.Key, askID, "s2", "Agreed.")
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s1,s2" {
		t.Fatalf("followers after human and repeat replies = %v, want [s1 s2]", got)
	}

	listed := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("list followers: status=%d body=%s", listed.Code, listed.Body.String())
	}
	if got := apitest.FollowerSessions(apitest.DecodeBody[displaymodel.AskV2](t, listed).Thread.Followers); strings.Join(got, ",") != "s1,s2" {
		t.Fatalf("listed followers = %v, want [s1 s2]", got)
	}
}

func askSessionsInBothLogs(t *testing.T, handler http.Handler, issueKey string) ([]string, bool) {
	t.Helper()
	v1, v1Present := apitest.AskSessionsOf(t, apitest.LatestCommentCreatedPayload(t, handler, issueKey))
	log := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"/events?sort=-seq", nil, "alice")
	if log.Code != http.StatusOK {
		t.Fatalf("read /api/v2 events: status=%d body=%s", log.Code, log.Body.String())
	}
	for _, event := range apitest.DecodeBody[core.PageForTest[struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}]](t, log).Items {
		if event.Type != "comment.created" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode /api/v2 comment.created payload: %v", err)
		}
		if v2, v2Present := apitest.AskSessionsOf(t, payload); v2Present != v1Present || !slices.Equal(v2, v1) {
			t.Fatalf("/api/v2's log ask_sessions = %v (present %v), want /api/v1's %v (present %v)", v2, v2Present, v1, v1Present)
		}
		return v1, v1Present
	}
	t.Fatalf("no comment.created event in /api/v2's log of %s", issueKey)
	return nil, false
}

func TestACommentInAnAsksThreadNamesTheSessionsThatOwnTheAsk(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask sessions", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	askID := testserver.OpenAskAs(t, handler, issue.Key, "s1", "Ship it?")
	if followed := followerRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/followers/s3", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s3"},
	}); followed.Code != http.StatusOK {
		t.Fatalf("s3 following: status=%d body=%s", followed.Code, followed.Body.String())
	}
	apitest.ReplyToAskAs(t, handler, issue.Key, askID, "s2", "I would hold.")
	if got, present := askSessionsInBothLogs(t, handler, issue.Key); !present || strings.Join(got, ",") != "s1,s3,s2" {
		t.Fatalf("s2's reply ask_sessions = %v (present %v), want [s1 s3 s2]: the asker, then each follower once, the replier among them", got, present)
	}

	if left := followerRequest(t, handler, http.MethodDelete, "/api/v2/asks/"+askID+"/followers/s1", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
	}); left.Code != http.StatusNoContent {
		t.Fatalf("s1 leaving its ask: status=%d body=%s", left.Code, left.Body.String())
	}
	if replied := apitest.DispatchRequest(t, handler, http.MethodPost, comments, map[string]any{
		"body": "Hold for now.", "ask_id": askID,
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice's reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if got, present := askSessionsInBothLogs(t, handler, issue.Key); !present || strings.Join(got, ",") != "s1,s3,s2" {
		t.Fatalf("alice's reply after s1 left ask_sessions = %v (present %v), want [s1 s3 s2]: s1 wrote the ask", got, present)
	}
	if replied := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Hold for a week.", "ask_id": askID,
	}, "alice", "ask-sessions-v2-reply"); replied.Code != http.StatusCreated {
		t.Fatalf("alice's /api/v2 reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if got, present := askSessionsInBothLogs(t, handler, issue.Key); !present || strings.Join(got, ",") != "s1,s3,s2" {
		t.Fatalf("alice's /api/v2 reply ask_sessions = %v (present %v), want [s1 s3 s2]", got, present)
	}

	if replied := apitest.DispatchRequest(t, handler, http.MethodPost, comments, map[string]any{
		"body": "Hold for a month.", "ask_id": strings.ToUpper(askID),
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice's reply to the ask's id in capitals: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if got, present := askSessionsInBothLogs(t, handler, issue.Key); !present || strings.Join(got, ",") != "s1,s3,s2" {
		t.Fatalf("the reply to the ask's id in capitals ask_sessions = %v (present %v), want [s1 s3 s2]", got, present)
	}
	apitest.ReplyToAskAs(t, handler, issue.Key, strings.ToUpper(askID), "s4", "I would hold too.")
	apitest.ReplyToAskAs(t, handler, issue.Key, "urn:uuid:"+askID, "s5", "So would I.")
	if refused := apitest.SessionRequest(t, handler, http.MethodPost, comments, map[string]any{
		"body": "To no ask.", "ask_id": "x" + askID + "y", "actor": map[string]any{"kind": "session", "id": "s6"},
	}); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"ASK_ID_INPUT"`) {
		t.Fatalf("a reply to an ask's id between two letters: status=%d body=%s, want 400 ASK_ID_INPUT", refused.Code, refused.Body.String())
	}
	var followers []string
	for _, edge := range apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/ask/" + askID}, "kind": {"followed_by"}}).Edges {
		followers = append(followers, edge.Node.ID)
	}
	if slices.Sort(followers); !slices.Equal(followers, []string{"s2", "s3", "s4", "s5"}) {
		t.Fatalf("the ask's node is followed by %v, want s2 and s3, and s4 and s5, which spelled the ask's id in other ways", followers)
	}

	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which region first?",
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("alice's ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	personAsk := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID
	if replied := apitest.DispatchRequest(t, handler, http.MethodPost, comments, map[string]any{
		"body": "East first.", "ask_id": personAsk,
	}, "bob"); replied.Code != http.StatusCreated {
		t.Fatalf("bob's reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if got, present := askSessionsInBothLogs(t, handler, issue.Key); !present || len(got) != 0 {
		t.Fatalf("a reply on a person's ask no session follows: ask_sessions = %v (present %v), want []", got, present)
	}

	if root := apitest.DispatchRequest(t, handler, http.MethodPost, comments, map[string]any{
		"body": "A note on the spec.",
	}, "alice"); root.Code != http.StatusCreated {
		t.Fatalf("alice's comment: status=%d body=%s", root.Code, root.Body.String())
	}
	if got, present := askSessionsInBothLogs(t, handler, issue.Key); present {
		t.Fatalf("a comment outside an ask's thread carries ask_sessions %v, want none", got)
	}
}

func TestApprovalHandBackFollowsItsActorWithoutChangingTheRequester(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approval hand-back followers", "A spec")
	first := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{
			"actor":   map[string]any{"kind": "session", "id": "s-architect"},
			"summary": "Names the initial proposal.",
		})
	if first.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", first.Code, first.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, first).Ask.ID
	if _, err := apitest.ReplaceDocumentText(database, documentService,
		issue.PrimaryArtifactID, "A revised spec",
		model.Actor{Kind: "session", ID: "s-architect"}); err != nil {
		t.Fatalf("revise document: %v", err)
	}
	if named := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "revised"}, "alice"); named.Code != http.StatusCreated {
		t.Fatalf("name revised version: status=%d body=%s", named.Code, named.Body.String())
	}
	handedBack := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{
			"actor":   map[string]any{"kind": "session", "id": "s-successor"},
			"summary": "Clarifies the rollout.",
		})
	if handedBack.Code != http.StatusCreated {
		t.Fatalf("hand approval back: status=%d body=%s", handedBack.Code, handedBack.Body.String())
	}
	type approvalResponse struct {
		Approval struct {
			RequestedBy *model.Actor `json:"requested_by"`
		} `json:"approval"`
	}
	if response := apitest.DecodeBody[approvalResponse](t, handedBack); response.Approval.RequestedBy == nil ||
		response.Approval.RequestedBy.ID != "s-architect" {
		t.Fatalf("hand-back requested_by = %#v, want s-architect", response.Approval.RequestedBy)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read artifact: status=%d body=%s", read.Code, read.Body.String())
	}
	if response := apitest.DecodeBody[approvalResponse](t, read); response.Approval.RequestedBy == nil ||
		response.Approval.RequestedBy.ID != "s-architect" {
		t.Fatalf("later requested_by = %#v, want s-architect", response.Approval.RequestedBy)
	}
	if followers := testserver.ReadAskFollowers(t, handler, askID); strings.Join(followers, ",") != "s-architect,s-successor" {
		t.Fatalf("hand-back followers = %v, want [s-architect s-successor]", followers)
	}
}

func TestAskBlockWrittenBySessionFollowsThatSession(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask block followers", "Context\n")
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s-writer"},
		"ops": []map[string]string{{
			"after":    "end",
			"markdown": ":::ask{#block-ask urgency=\"high\" multiple=\"false\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait\n:::\n",
			"op":       "insert",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	askID := testwait.UntilPolling(t, 10*time.Millisecond, "the typed ask block to settle into the inbox", func() (string, bool) {
		for _, ask := range inboxAsks[model.Ask](t, handler, "alice") {
			if ask.BlockID != nil && *ask.BlockID == "block-ask" {
				return ask.ID, true
			}
		}
		return "", false
	})
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s-writer" {
		t.Fatalf("ask block followers = %v, want [s-writer]", got)
	}
}

func followerRequest(t *testing.T, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	if body == nil {
		request := httptest.NewRequest(method, target, nil)
		request.Header.Set("Authorization", "Bearer agent-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	return apitest.SessionRequest(t, handler, method, target, body)
}

func TestASessionFollowsAndUnfollowsOnlyItself(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Self follow", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "s1", "Ship it?")
	apitest.ReplyToAskAs(t, handler, issue.Key, askID, "s2", "Hold.")

	forbidden := followerRequest(t, handler, http.MethodDelete, "/api/v2/asks/"+askID+"/followers/s2", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if forbidden.Code != http.StatusForbidden || !strings.Contains(forbidden.Body.String(), `"code":"FOLLOWER_FORBIDDEN"`) {
		t.Fatalf("s1 removing s2: status=%d body=%s", forbidden.Code, forbidden.Body.String())
	}
	noBody := followerRequest(t, handler, http.MethodDelete, "/api/v2/asks/"+askID+"/followers/s1", nil)
	if noBody.Code != http.StatusBadRequest || !strings.Contains(noBody.Body.String(), `"code":"ACTOR_KIND"`) {
		t.Fatalf("bearer without a body: status=%d body=%s", noBody.Code, noBody.Body.String())
	}

	padded := followerRequest(t, handler, http.MethodDelete, "/api/v2/asks/"+askID+"/followers/s1", map[string]any{
		"actor": map[string]any{"kind": "session", "id": " s1"},
	})
	if padded.Code != http.StatusForbidden || !strings.Contains(padded.Body.String(), `"code":"FOLLOWER_FORBIDDEN"`) {
		t.Fatalf("a body naming %q on s1's row: status=%d body=%s", " s1", padded.Code, padded.Body.String())
	}

	removed := followerRequest(t, handler, http.MethodDelete, "/api/v2/asks/"+askID+"/followers/s1", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if removed.Code != http.StatusNoContent {
		t.Fatalf("s1 unfollowing: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s2" {
		t.Fatalf("followers after s1 left = %v, want [s2]", got)
	}
	missing := followerRequest(t, handler, http.MethodDelete, "/api/v2/asks/"+askID+"/followers/s1", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"FOLLOWER_NOT_FOUND"`) {
		t.Fatalf("unfollowing twice: status=%d body=%s", missing.Code, missing.Body.String())
	}

	added := followerRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/followers/s1", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if added.Code != http.StatusOK {
		t.Fatalf("s1 following again: status=%d body=%s", added.Code, added.Body.String())
	}
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s2,s1" {
		t.Fatalf("followers after s1 rejoined = %v, want [s2 s1]", got)
	}
	again := followerRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/followers/s1", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if again.Code != http.StatusOK {
		t.Fatalf("following twice: status=%d body=%s", again.Code, again.Body.String())
	}
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s2,s1" {
		t.Fatalf("followers after a repeat follow = %v, want [s2 s1]", got)
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", events.Code, events.Body.String())
	}
	var followerEvents []string
	for _, event := range apitest.DecodeBody[[]struct {
		Type    string `json:"type"`
		Actor   model.Actor
		Payload struct {
			AskID     string      `json:"ask_id"`
			SessionID string      `json:"session_id"`
			By        model.Actor `json:"by"`
		} `json:"payload"`
	}](t, events) {
		if !strings.HasPrefix(event.Type, "ask.follower_") {
			continue
		}
		if event.Payload.AskID != askID || event.Payload.By.ID != "s1" || event.Actor.ID != "s1" {
			t.Fatalf("follower event = %#v", event)
		}
		followerEvents = append(followerEvents, event.Type+":"+event.Payload.SessionID)
	}
	if strings.Join(followerEvents, " ") != "ask.follower_removed:s1 ask.follower_added:s1" {
		t.Fatalf("follower events = %v", followerEvents)
	}
}

// TestAFollowerWritePastTheRouterAsAnotherSessionIsTheServersFault: a follower write whose caller
// holds no person scope and acts as a session other than the path's, which the follower rule
// refuses before the handler runs (gatePathSession), is answered 500 by the handler's own read of
// who writes, as a subscriber's removal answers its own, and is never recorded as that other session. A caller that acts as the path's session is recorded as it.
func TestAFollowerWritePastTheRouterAsAnotherSessionIsTheServersFault(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Past the router", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "s-0", "Ship it?")
	served := testserver.DirectServer(deps)
	for _, c := range []struct {
		why    string
		caller model.Actor
		body   string
		status int
		stored string
	}{
		{"the shared token naming another session", model.Actor{}, `{"actor":{"kind":"session","id":"s-1"}}`, http.StatusInternalServerError, "s-0"},
		{"a broker token proving another session", model.Actor{Kind: "session", ID: "s-1", Proven: true}, `{}`, http.StatusInternalServerError, "s-0"},
		{"the shared token naming the path's session", model.Actor{}, `{"actor":{"kind":"session","id":"s-2"}}`, http.StatusNoContent, "s-0,s-2"},
	} {
		request := httptest.NewRequest(http.MethodPut, "/api/v1/asks/"+askID+"/followers/s-2", strings.NewReader(c.body))
		request.Header.Set("Content-Type", "application/json")
		request.SetPathValue("id", askID)
		request.SetPathValue("session_id", "s-2")
		response := httptest.NewRecorder()
		api.ServerAskRoutesForTest(served).Follow(response, request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: c.caller}))))
		if response.Code != c.status {
			t.Errorf("%s: answered %d %s, want %d", c.why, response.Code, response.Body.String(), c.status)
		}
		if followers := strings.Join(testserver.ReadAskFollowers(t, handler, askID), ","); followers != c.stored {
			t.Errorf("%s: %s follow the ask, want %s", c.why, followers, c.stored)
		}
	}
	type followerEvent struct {
		Type    string                        `json:"type"`
		Actor   model.Actor                   `json:"actor"`
		Payload model.AskFollowerEventPayload `json:"payload"`
	}
	events := slices.DeleteFunc(apitest.DecodeBody[[]followerEvent](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")),
		func(event followerEvent) bool { return !strings.HasPrefix(event.Type, "ask.follower_") })
	if len(events) != 1 || events[0].Type != "ask.follower_added" || events[0].Payload.SessionID != "s-2" || events[0].Payload.By.ID != "s-2" || events[0].Actor.ID != "s-2" {
		t.Errorf("the three writes left the follower events %+v, want one: s-2, added by itself", events)
	}
}

func TestAHumanAddsAndRemovesAnyFollower(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Human follow", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "s1", "Ship it?")
	apitest.ReplyToAskAs(t, handler, issue.Key, askID, "s2", "Hold.")

	request := httptest.NewRequest(http.MethodDelete, "/api/v2/asks/"+askID+"/followers/s2", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	removed := httptest.NewRecorder()
	handler.ServeHTTP(removed, request)
	if removed.Code != http.StatusNoContent {
		t.Fatalf("human removing s2 without a body: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s1" {
		t.Fatalf("followers after human removed s2 = %v, want [s1]", got)
	}

	request = httptest.NewRequest(http.MethodPut, "/api/v2/asks/"+askID+"/followers/s3", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	added := httptest.NewRecorder()
	handler.ServeHTTP(added, request)
	if added.Code != http.StatusOK {
		t.Fatalf("human adding s3: status=%d body=%s", added.Code, added.Body.String())
	}
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s1,s3" {
		t.Fatalf("followers after human added s3 = %v, want [s1 s3]", got)
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	var seen []string
	for _, event := range apitest.DecodeBody[[]struct {
		Type    string `json:"type"`
		Notify  bool   `json:"notify"`
		Payload struct {
			SessionID string      `json:"session_id"`
			By        model.Actor `json:"by"`
		} `json:"payload"`
	}](t, events) {
		if !strings.HasPrefix(event.Type, "ask.follower_") {
			continue
		}
		if event.Payload.By.Kind != "user" || event.Payload.By.ID != "alice" || !event.Notify {
			t.Fatalf("human follower event = %#v", event)
		}
		seen = append(seen, event.Type+":"+event.Payload.SessionID)
	}
	if strings.Join(seen, " ") != "ask.follower_removed:s2 ask.follower_added:s3" {
		t.Fatalf("follower events = %v", seen)
	}

	unknown := httptest.NewRequest(http.MethodDelete, "/api/v2/asks/"+askID+"/followers/nobody", nil)
	unknown.Header.Set("X-Dispatch-User", "alice")
	notFound := httptest.NewRecorder()
	handler.ServeHTTP(notFound, unknown)
	if notFound.Code != http.StatusNotFound || !strings.Contains(notFound.Body.String(), `"code":"FOLLOWER_NOT_FOUND"`) {
		t.Fatalf("human removing a non-follower: status=%d body=%s", notFound.Code, notFound.Body.String())
	}
	badAsk := httptest.NewRequest(http.MethodGet, "/api/v2/asks/not-a-uuid?include=thread", nil)
	badAsk.Header.Set("X-Dispatch-User", "alice")
	badID := httptest.NewRecorder()
	handler.ServeHTTP(badID, badAsk)
	if badID.Code != http.StatusNotFound || !strings.Contains(badID.Body.String(), `"code":"ASK_NOT_FOUND"`) {
		t.Fatalf("followers of a malformed ask id: status=%d body=%s", badID.Code, badID.Body.String())
	}
}

func TestAV2FollowReadsItsAnswerBeforeItCommits(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "FOLV", "Followed", "# Spec\n\nA passage.")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asker", "Which way?")
	target := "/api/v2/asks/" + askID + "/followers/session-follower"
	alter := func(t *testing.T, statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	alter(t, `alter table ask_followers rename column since to since_unread`)
	failed := apitest.KeyedRequest(t, handler, http.MethodPut, target, nil, "alice", "follow-read-back-1")
	alter(t, `alter table ask_followers rename column since_unread to since`)
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("a follow whose answer could not be read answered %d %s, want 500", failed.Code, failed.Body.String())
	}
	if followers := testserver.ReadAskFollowers(t, handler, askID); slices.Contains(followers, "session-follower") {
		t.Fatalf("a follow that answered 500 left the followers %v, want it rolled back", followers)
	}
	retried := apitest.KeyedRequest(t, handler, http.MethodPut, target, nil, "alice", "follow-read-back-1")
	if retried.Code != http.StatusOK || apitest.Replayed(retried) {
		t.Fatalf("the retry under the failed follow's key answered %d %s (replayed %v), want a follow of its own",
			retried.Code, retried.Body.String(), apitest.Replayed(retried))
	}
	answered := apitest.DecodeBody[model.AskFollower](t, retried)
	fresh := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil)
	if fresh.Code != http.StatusOK {
		t.Fatalf("read the followers: %d %s", fresh.Code, fresh.Body.String())
	}
	for _, follower := range apitest.DecodeBody[displaymodel.AskV2](t, fresh).Thread.Followers {
		if follower.SessionID == "session-follower" {
			if !follower.Since.Equal(answered.Since) {
				t.Fatalf("the follow answered since %v, and a fresh read holds %v", answered.Since, follower.Since)
			}
			return
		}
	}
	t.Fatalf("the follow answered %+v, and a fresh read of the followers holds no such follower", answered)
}

func TestAFollowApprovedInAPlanIsRefusedOnceTheFollowingMoved(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Planned follow", "A spec")
	for _, row := range []struct {
		name, method, session string
		shown                 bool
	}{
		{"the session to add follows by now", http.MethodPut, "s1", false},
		{"the session to remove has left", http.MethodDelete, "s2", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			askID := testserver.OpenAskAs(t, handler, issue.Key, "s1", "Ship it?")
			var kept bool
			approved := core.NewGoingRouteMutationForTest(core.GoingRouteMutationFieldsForTest{Item: askID, Session: row.session, Following: &row.shown,
				Keep: func(context.Context, pgx.Tx, core.GoingKept) error {
					kept = true
					return nil
				}})
			request := apitest.NewDispatchRequest(t, row.method, "/api/v2/asks/"+askID+"/followers/"+row.session, nil, "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(going.WithGoingMutationForTest(request.Context(), approved)))
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ISSUE_CHANGED"`) || kept {
				t.Errorf("the approved row answered %d %s and was recorded as applied: %t, want 409 ISSUE_CHANGED and no record", response.Code, response.Body.String(), kept)
			}
			if got := testserver.ReadAskFollowers(t, handler, askID); !slices.Equal(got, []string{"s1"}) {
				t.Errorf("the refused row left the followers %q, want s1 alone", got)
			}
		})
	}
}

func TestApprovalAskFollowsItsRequestingSession(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approval followers", "A spec")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s-architect"},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", response.Code, response.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, response).Ask.ID
	if got := testserver.ReadAskFollowers(t, handler, askID); strings.Join(got, ",") != "s-architect" {
		t.Fatalf("approval ask followers = %v, want [s-architect]", got)
	}
}
