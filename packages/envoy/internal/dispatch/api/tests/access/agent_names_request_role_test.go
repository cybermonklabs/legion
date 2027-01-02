//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The request role may not run the functions of the policies on rows about an agent, so a route that leaves the question of whom
// its reader sees to a policy fails. Alice's agent in a private project is hidden from bob, a full member, with its conversation,
// and each agent but his own from dave, a member of one project. No server sends these routes as the request role yet, so the
// index check at the end of the process leaves their statements out.
func TestEachRouteThatNamesAgentsAsksOnceWhomItsReaderSees(t *testing.T) {
	t.Parallel()
	const (
		bob, dave                          = "bob", "dave@d.example"
		openAgent, hiddenAgent, davesAgent = "ses_open", "ses_hidden", "ses_of_dave"
	)
	listener, _ := apitest.NewMentionListener(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Rebuild the quay", "What it takes.").Key
	apitest.CreateInteractionIssue(t, rig.Handler, apitest.PrivateTestProject, "A private issue", "Who reads it.")
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, dave, "restricted", apitest.BrokerTestProject)
	start := apitest.DatabaseClock(t, rig.Database)
	for _, agent := range []struct{ session, person, project string }{
		{openAgent, "alice", apitest.BrokerTestProject}, {hiddenAgent, "alice", apitest.PrivateTestProject}, {davesAgent, dave, apitest.BrokerTestProject},
	} {
		apitest.SeedSession(t, rig.Database, agent.session, agent.project)
		apitest.SeedExec(t, rig.Database, "the person of "+agent.session, `insert into session_owners (session_id, login) values ($1, $2)`, agent.session, agent.person)
		apitest.InsertEventRow(t, rig.Database, issue, "comment.created",
			`{"kind":"session","id":"`+agent.session+`","origin":{"session_title":"Title of `+agent.session+`"}}`, `{}`, start)
		sent := apitest.WantStatus(t, "bob writes to "+agent.session, apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
			"/api/v2/agents/"+agent.session+"/comments", map[string]any{"body": "Is the quay dry?", "delivery": "steer"}, bob), http.StatusCreated)
		root := apitest.DecodeBody[struct{ ID string }](t, sent).ID
		testserver.AwaitIntentsSettled(t, rig.Database, root)
		apitest.WantStatus(t, agent.session+" answers", rig.Agent(t, agent.session, agent.person, "the token of "+agent.session)(http.MethodPost,
			"/api/v2/comments/"+root+"/replies", map[string]any{"body": "It is dry.", "attempt": 1}), http.StatusCreated)
	}
	davesToken := apitest.MintListingToken(t, rig.Handler, dave, "a token that proves no session", []string{apitest.BrokerTestProject})
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.PrivateTestProject)

	routes := testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/me/inbox", "GET /api/v2/me/threads", "GET /api/v2/issues/{key}",
		"GET /api/v2/agents/{session_id}/check-ins", "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	requests := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unjudged, _ := storetest.WithOwnRequestStatements(r.Context())
		routes.ServeHTTP(w, r.WithContext(unjudged))
	})
	apitest.SeedExec(t, rig.Database, "keep requests from the policies' functions",
		`revoke execute on function public.dispatch_agents_hidden(), public.dispatch_agents_own() from `+store.RequestRole)
	inboxNames := func(response *httptest.ResponseRecorder) map[string]string {
		names := map[string]string{}
		for _, item := range apitest.DecodeBody[inbox.MeInboxForTest](t, response).Items {
			names[item.Thread.Session.ID] = item.Thread.Session.Name
		}
		return names
	}
	threadNames := func(response *httptest.ResponseRecorder) map[string]string {
		names := map[string]string{}
		for _, row := range apitest.DecodeBody[apitest.MyThreadsV2](t, response).Items {
			names[row.Session.ID] = row.Session.Name
		}
		return names
	}
	writerNames := func(response *httptest.ResponseRecorder) map[string]string {
		names := map[string]string{}
		for _, span := range apitest.DecodeBody[struct {
			Timeline struct {
				Writes []struct {
					Session string  `json:"session_id"`
					Title   *string `json:"title"`
				} `json:"outside_writes"`
			} `json:"timeline"`
		}](t, response).Timeline.Writes {
			names[span.Session] = span.Session
			if span.Title != nil {
				names[span.Session] = *span.Title
			}
		}
		return names
	}
	timeline := "/api/v2/issues/" + issue + "?exclude=artifacts&include=timeline"
	conversations := map[string]string{openAgent: "Title of " + openAgent, davesAgent: "Title of " + davesAgent}
	for _, read := range []struct {
		reader, path string
		named        func(response *httptest.ResponseRecorder) map[string]string
		want         map[string]string
	}{
		{bob, "/api/v2/me/inbox", inboxNames, conversations},
		{bob, "/api/v2/me/threads?kind=agent", threadNames, conversations},
		{bob, timeline, writerNames, map[string]string{openAgent: "Title of " + openAgent, davesAgent: "Title of " + davesAgent, hiddenAgent: hiddenAgent}},
		{dave, timeline, writerNames, map[string]string{openAgent: openAgent, davesAgent: "Title of " + davesAgent, hiddenAgent: hiddenAgent}},
	} {
		response := apitest.DispatchRequest(t, requests, http.MethodGet, read.path, nil, read.reader)
		if response.Code != http.StatusOK {
			t.Errorf("%s's GET %s: %d %s", read.reader, read.path, response.Code, response.Body)
			continue
		}
		if got := read.named(response); !maps.Equal(got, read.want) {
			t.Errorf("%s's GET %s names the agents %v, want %v", read.reader, read.path, got, read.want)
		}
	}
	for _, session := range []string{davesAgent, openAgent} {
		for _, list := range []string{"check-ins", "unsubscribe-requests"} {
			path := "/api/v2/agents/" + session + "/" + list
			if response := apitest.AgentRequest(t, requests, http.MethodGet, path, nil, davesToken); response.Code != http.StatusOK {
				t.Errorf("GET %s by a token of dave: %d %s", path, response.Code, response.Body)
			}
		}
	}
}
