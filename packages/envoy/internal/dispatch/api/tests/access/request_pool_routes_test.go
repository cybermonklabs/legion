//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type askedOfStore struct {
	Role    string   `json:"role"`
	Sees    []string `json:"sees"`
	Person  string   `json:"person"`
	Session string   `json:"session"`
	HeldTo  string   `json:"held_to"`
	Open    string   `json:"open"`
}

// TestARouteOnTheRequestPoolAsksAsItsCaller serves one address twice, with OnRequestPool and without, and its handler asks the
// store of its request who it works as. With the field, the database has the request role and everything of the caller: the
// projects that they see, the person, the session, and the one project that their token writes to. A private project's own
// daemon sees that project there although its person doesn't, and a token that names no project sees no private one although
// its person does. Without the field, the handler gets the tables' owner.
func TestARouteOnTheRequestPoolAsksAsItsCaller(t *testing.T) {
	t.Parallel()
	const ownDaemon, ownScope = "the private project's own daemon", "a token under its person's own scope"
	var roles storetest.RequestRoles
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, func() *storetest.RequestRoles { return &roles }, storetest.Request, api.RegisterForTest),
	})
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)
	rig.Broker.Says(ownScope, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))

	serve := func(onRequests bool) http.Handler {
		at := slices.IndexFunc(api.ServerRoutesForTest(rig.Served), func(route core.ApiRouteForTest) bool {
			return route.Method+" "+route.Pattern == "GET /api/v2/projects"
		})
		route := api.ServerRoutesForTest(rig.Served)[at]
		route.OnRequestPool = onRequests
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			var asked askedOfStore
			if err := rig.Served.StoreOf(r.Context()).Pool.QueryRow(r.Context(), `select current_user::text,
				coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'),
				coalesce(current_setting('dispatch.viewer_person', true), ''), coalesce(current_setting('dispatch.viewer_session', true), ''),
				coalesce(current_setting('dispatch.viewer_project', true), ''), coalesce(current_setting('dispatch.viewer_open', true), '')`).
				Scan(&asked.Role, &asked.Sees, &asked.Person, &asked.Session, &asked.HeldTo, &asked.Open); err != nil {
				t.Errorf("ask the store of the request: %v", err)
			}
			routing.WriteJSON(w, http.StatusOK, asked)
		}
		return api.ServerRouteHandlerForTest(rig.Served, route)
	}
	ask := func(handler http.Handler, request *http.Request) askedOfStore {
		t.Helper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		apitest.RequireTaken(t, "ask the store", answer, http.StatusOK)
		return apitest.DecodeBody[askedOfStore](t, answer)
	}
	moved, stays := serve(true), serve(false)
	for _, caller := range []struct {
		name, token, person, session, heldTo string
		seesPrivate                          bool
	}{
		{"a member's token for the public project", apitest.ScopedToken, apitest.BrokerTestPerson, apitest.BrokerTestSession, apitest.BrokerTestProject, false},
		{"a member's token for the private project", apitest.NamingToken, apitest.BrokerTestPerson, apitest.BrokerTestSession, apitest.PrivateTestProject, true},
		{ownScope, ownScope, apitest.BrokerTestPerson, apitest.BrokerTestSession, "", false},
		{ownDaemon, ownDaemon, daemon.Person, daemon.Session, apitest.PrivateTestProject, true},
	} {
		request := func() *http.Request {
			return rig.Caller.Presenting(t, http.MethodGet, "/api/v2/projects", caller.token, nil)
		}
		got := ask(moved, request())
		t.Logf("%s: %+v", caller.name, got)
		if got.Role != store.RequestRole || got.Person != caller.person || got.Session != caller.session || got.HeldTo != caller.heldTo || slices.Contains(got.Sees, apitest.PrivateTestProject) != caller.seesPrivate {
			t.Errorf("%s works as %+v, want the role %s, %s in the session %s, held to %q, seeing the private project: %t",
				caller.name, got, store.RequestRole, caller.person, caller.session, caller.heldTo, caller.seesPrivate)
		}
		if want := storetest.Login(t, rig.Database); ask(stays, request()).Role != want {
			t.Errorf("%s works as %s on a route without OnRequestPool, want %s", caller.name, ask(stays, request()).Role, want)
		}
	}
}
