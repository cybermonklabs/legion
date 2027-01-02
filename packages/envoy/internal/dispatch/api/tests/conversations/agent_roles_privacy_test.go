//go:build testhooks

package conversations_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// A role's name can give a project in three places: before the dot of a claim, in a Legion role, and by the issue that a Legion
// worker works on. An agent that the reader sees is listed without each role that gives a hidden project in any of them, and a
// filter by such a role answers exactly as for a role that nobody holds.
func TestAnAgentIsListedWithoutItsRoleForAHiddenProject(t *testing.T) {
	t.Parallel()
	const session = "session-of-SEEN-0001"
	visible := []string{"a-role-of-no-project", "legion-seen-tester", "legion-nosuch-tester", "SEEN.reviewer", "legion-seen-seen-7-tester"}
	hidden := []string{"legion-hidden-tester", "HIDDEN.reviewer", "SEEN.legion-hidden-tester", "HIDDEN.legion-seen-tester",
		"legion-seen-hidden-7-tester", "legion-hidden-seen-7-tester"}
	every := slices.Concat(visible, hidden)
	listener, _ := apitest.SessionsListener(t, `[{"session_id":"`+session+`","title":"seen","machine_id":"example-listener","projects":["`+apitest.SightSeen+`"],"roles":["`+
		strings.Join(every, `","`)+`"],"last_seen":200}]`)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener}), func(f *routedrives.SightFixture) {
		apitest.SeedExec(t, f.Rig.Database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightSeen)
	})
	type agent struct {
		SessionID string   `json:"session_id"`
		Roles     []string `json:"roles"`
	}
	requireRoles := func(path, login string, want []string) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body)
		}
		var agents []agent
		if path == "/api/v1/agents" {
			agents = apitest.DecodeBody[[]agent](t, response)
		} else {
			agents = apitest.DecodeBody[core.PageForTest[agent]](t, response).Items
		}
		if len(agents) != 1 || agents[0].SessionID != session || !slices.Equal(agents[0].Roles, want) {
			t.Errorf("GET %s as %s lists %+v, want %s with the roles %q", path, login, agents, session, want)
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, path := range []string{"/agents", "/agents/states?id=" + session, "/agents/states?role=legion-seen-tester"} {
			requireRoles(version+path, apitest.SightControl, every)
			requireRoles(version+path, apitest.SightOutsider, visible)
		}
		nobodys := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, version+"/agents/states?role=a-role-nobody-holds", nil, apitest.SightOutsider)
		for _, role := range hidden {
			path := version + "/agents/states?role=" + role
			requireRoles(path, apitest.SightControl, every)
			held := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightOutsider)
			if held.Code != http.StatusOK || held.Code != nobodys.Code || held.Body.String() != nobodys.Body.String() {
				t.Errorf("GET %s as %s: %d %s, want what a role nobody holds gets: %d %s",
					path, apitest.SightOutsider, held.Code, held.Body, nobodys.Code, nobodys.Body)
			}
		}
	}
}
