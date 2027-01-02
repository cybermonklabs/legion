//go:build testhooks

package access_test

import (
	"context"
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
	Begun   string   `json:"begun"`
	Inner   string   `json:"inner"`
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
// its person does. Without the field, the handler gets the tables' owner, also where a route with the field serves it inside its
// own request. A transaction that the handler begins has the role of its store. The server's own record of a write outside the
// database is the owner's on both: it is written although the request role finds no key. It needs the owner rule that every
// route that writes has, so this route that reads gets the rule too.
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

	storetest.HideFromRequests(t, rig.Database, "request_keys", "true")
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ($1, 'held', '', 'GET', '/')`, apitest.BrokerTestPerson); err != nil {
		t.Fatalf("keep a key: %v", err)
	}
	claim := core.RequestKeyClaim{Login: apitest.BrokerTestPerson, Key: "held", Generation: "held", Attempt: 1}
	if err := rig.Database.Pool.QueryRow(t.Context(), `select created_at from request_keys where idempotency_key = 'held'`).Scan(&claim.CreatedAt); err != nil {
		t.Fatalf("read the key: %v", err)
	}

	token := ""
	request := func() *http.Request {
		return rig.Caller.Presenting(t, http.MethodGet, "/api/v2/projects", token, nil)
	}
	serve := func(onRequests bool, inner http.Handler) http.Handler {
		at := slices.IndexFunc(api.ServerRoutesForTest(rig.Served), func(route core.ApiRouteForTest) bool {
			return route.Method+" "+route.Pattern == "GET /api/v2/projects"
		})
		route := api.ServerRoutesForTest(rig.Served)[at]
		route.OnRequestPool = onRequests
		route.OwnerRules = append(slices.Clone(route.OwnerRules), store.OwnerMaintainsRequestKeys)
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			var asked askedOfStore
			if err := rig.Served.StoreOf(r.Context()).Pool.QueryRow(r.Context(), `select current_user::text,
				coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'),
				coalesce(current_setting('dispatch.viewer_person', true), ''), coalesce(current_setting('dispatch.viewer_session', true), ''),
				coalesce(current_setting('dispatch.viewer_project', true), ''), coalesce(current_setting('dispatch.viewer_open', true), '')`).
				Scan(&asked.Role, &asked.Sees, &asked.Person, &asked.Session, &asked.HeldTo, &asked.Open); err != nil {
				t.Errorf("ask the store of the request: %v", err)
			}
			asked.Begun = beginsAs(t, rig.Served, r.Context())
			if err := rig.Served.BeforeOutsideWrite(context.WithValue(r.Context(), core.RequestKeyClaimKey{}, claim)); err != nil {
				t.Errorf("record that a write outside the database starts: %v", err)
			}
			if inner != nil {
				answer := httptest.NewRecorder()
				inner.ServeHTTP(answer, request().WithContext(r.Context()))
				apitest.RequireTaken(t, "serve the route inside", answer, http.StatusOK)
				asked.Inner = apitest.DecodeBody[askedOfStore](t, answer).Role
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
	stays, owner := serve(false, nil), storetest.Login(t, rig.Database)
	moved := serve(true, stays)
	for _, caller := range []struct {
		name, token, person, session, heldTo string
		seesPrivate                          bool
	}{
		{"a member's token for the public project", apitest.ScopedToken, apitest.BrokerTestPerson, apitest.BrokerTestSession, apitest.BrokerTestProject, false},
		{"a member's token for the private project", apitest.NamingToken, apitest.BrokerTestPerson, apitest.BrokerTestSession, apitest.PrivateTestProject, true},
		{ownScope, ownScope, apitest.BrokerTestPerson, apitest.BrokerTestSession, "", false},
		{ownDaemon, ownDaemon, daemon.Person, daemon.Session, apitest.PrivateTestProject, true},
	} {
		token = caller.token
		got := ask(moved, request())
		t.Logf("%s: %+v", caller.name, got)
		if got.Role != store.RequestRole || got.Person != caller.person || got.Session != caller.session || got.HeldTo != caller.heldTo || slices.Contains(got.Sees, apitest.PrivateTestProject) != caller.seesPrivate {
			t.Errorf("%s works as %+v, want the role %s, %s in the session %s, held to %q, seeing the private project: %t",
				caller.name, got, store.RequestRole, caller.person, caller.session, caller.heldTo, caller.seesPrivate)
		}
		if got.Begun != store.RequestRole || got.Inner != owner {
			t.Errorf("%s begins a transaction as %s, want %s, and a route without OnRequestPool inside works as %s, want %s", caller.name, got.Begun, store.RequestRole, got.Inner, owner)
		}
		if got := ask(stays, request()); got.Role != owner || got.Begun != owner {
			t.Errorf("%s works as %s and begins a transaction as %s on a route without OnRequestPool, want %s", caller.name, got.Role, got.Begun, owner)
		}
	}
}

func beginsAs(t *testing.T, served *api.ServerForTest, ctx context.Context) (role string) {
	t.Helper()
	tx, err := served.Begin(ctx)
	if err != nil {
		t.Errorf("begin a transaction: %v", err)
		return ""
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
		t.Errorf("ask the transaction for its role: %v", err)
	}
	return role
}
