//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func pagedFollows(t *testing.T) pagedList {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, nil)
	apitest.SeedExec(t, database, "project VAULT", `insert into projects (key, name, default_assignee) values ('VAULT', 'VAULT', 'alice')`)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+testserver.CreateTestIssue(t, handler, "PAGE", "Followed")+"/asks",
		map[string]any{"question": "Who follows this?"}, "alice")
	apitest.RequireTaken(t, "ask a question", asked, http.StatusCreated)
	ask := apitest.DecodeBody[struct{ ID string }](t, asked).ID
	const first, hidden, last = "session-page-00", "session-page-035", "session-page-90"
	followers := []string{"session-page-01", "session-page-02", "session-page-03", "session-page-04", "session-page-05", "session-page-06"}
	for _, agent := range append([]string{first, last}, followers...) {
		apitest.SeedSession(t, database, agent, "PAGE")
	}
	apitest.SeedSession(t, database, hidden, "VAULT")
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}
	leave := func(agent string) {
		t.Helper()
		facts.UnfollowAsk(t, database.Pool, ask, agent)
	}
	return pagedList{
		target: "/api/v2/follows?node=" + ask, id: "agent", send: as("bob"), sendAll: as("alice"), hidden: hidden, leave: leave,
		seed: func() {
			for _, agent := range append([]string{hidden}, followers...) {
				facts.FollowAsk(t, database.Pool, ask, agent)
			}
			leave(first)
			leave(last)
		},
		join: func(atStart bool) {
			if atStart {
				facts.FollowAsk(t, database.Pool, ask, first)
			} else {
				facts.FollowAsk(t, database.Pool, ask, last)
			}
		},
	}
}
