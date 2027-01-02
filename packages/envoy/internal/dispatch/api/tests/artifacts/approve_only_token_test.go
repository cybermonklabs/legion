//go:build testhooks

package artifacts_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
)

func refusedAsApproveOnly(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusForbidden && apitest.GateRefusalOf(response).Code == contracts.DispatchApproveOnlyToken
}

// TestAnApproveOnlyTokenApprovesAsItsPersonAndNothingElse: Dispatch's registered server answers
// the approve-only token's review of a document 201 and records the review as its person's, while
// the person-scoped token of the same session - the box's own - is refused 403
// OAUTH_SCOPE_REQUIRED naming approve on the same route. The approve-only token's comment on the
// issue, its mint and change of a personal token, and its change of the project's access record are
// refused 403 APPROVE_ONLY_TOKEN, and neither the comment nor the token is recorded. Each holds on
// /api/v1 and on /api/v2.
func TestAnApproveOnlyTokenApprovesAsItsPersonAndNothingElse(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	for _, version := range testserver.ApproveOnlyVersions {
		t.Run(version.Prefix, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, rig.Handler, version.Project, "Approve through the proxy", "A document to approve.\n")
			reviews := version.Prefix + "/artifacts/" + issue.PrimaryArtifactID + "/reviews"

			refused := rig.Send(t, rig.Person, http.MethodPost, reviews, map[string]any{"state": "approved"})
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
				t.Fatalf("the person-scoped token's review = %d %s; want 403 %s", refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.V1Name())
			}

			approved := rig.Send(t, rig.ApproveOnly, http.MethodPost, reviews, map[string]any{"state": "approved"})
			if approved.Code != http.StatusCreated {
				t.Fatalf("the approve-only token's review = %d %s; want 201", approved.Code, approved.Body.String())
			}
			var review struct {
				State string `json:"state"`
				Actor struct {
					Kind string          `json:"kind"`
					ID   string          `json:"id"`
					Act  *model.ActorAct `json:"act"`
				} `json:"actor"`
			}
			if err := json.Unmarshal(approved.Body.Bytes(), &review); err != nil {
				t.Fatalf("decode the review: %v", err)
			}
			if review.Actor.Kind != "user" || review.Actor.ID != apitest.BrokerTestPerson || review.State != "approved" {
				t.Fatalf("the review = %+v; want an approval by %s", review, apitest.BrokerTestPerson)
			}
			if review.Actor.Act == nil || !slices.Equal(review.Actor.Act.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
				t.Fatalf("the review's act = %+v; want the scopes person and approve and no other", review.Actor.Act)
			}

			comment, tokenName := "an approve-only token's comment on "+version.Prefix, "minted through the proxy on "+version.Prefix
			for _, write := range []struct {
				method, path string
				body         any
			}{
				{http.MethodPost, version.Prefix + "/issues/" + issue.Key + "/comments", map[string]any{"body": comment}},
				{http.MethodPost, version.Prefix + "/me/agent-tokens", map[string]any{"name": tokenName, "scopes": []string{model.ScopePerson, model.ScopeApprove}}},
				{http.MethodPatch, version.Prefix + "/me/agent-tokens/00000000-0000-4000-8000-000000000001", map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}},
				{http.MethodPut, "/api/v2/projects/" + version.Project + "/access", map[string]any{"visibility": model.ProjectPublic}},
			} {
				response := rig.Send(t, rig.ApproveOnly, write.method, write.path, write.body)
				if !refusedAsApproveOnly(response) {
					t.Errorf("%s %s under the approve-only token = %d %s; want 403 %s", write.method, write.path, response.Code, response.Body.String(), contracts.DispatchApproveOnlyToken)
				}
			}
			var comments, tokens int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comments where body = $1`, comment).Scan(&comments); err != nil {
				t.Fatal(err)
			}
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from agent_tokens where name = $1`, tokenName).Scan(&tokens); err != nil {
				t.Fatal(err)
			}
			if comments != 0 || tokens != 0 {
				t.Fatalf("the refused writes recorded %d comments and %d tokens; want none", comments, tokens)
			}
		})
	}
}

// TestEveryRowTheApproveListDoesNotNameRefusesAnApproveOnlyTokenBeforeItsHandler walks every row of
// the registered table, its test hooks in: each caller-introspection route answers 200; each hosted
// CI row answers the hosted CI resolver's refusal (apitest.NotTheHostedCIResolversRefusal), since it
// reads a GitHub-hosted job's Actions OIDC token alone; each other row the approve list does not
// name, GET /ws/live and GET /ws/doc/{room}, answers 403 APPROVE_ONLY_TOKEN; and each row the list
// names whole answers anything but that refusal.
// TestAnApproveOnlyTokenIsHeldToTheStatesOfAByStateRoute walks rows the list names by state. A walk
// that walked nothing fails.
func TestEveryRowTheApproveListDoesNotNameRefusesAnApproveOnlyTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	walked, listed, introspection, hosted := 0, 0, 0, 0
	walking := testserver.ReadOnlyWalkToken{Name: "the approve-only token", Token: rig.ApproveOnly}
	visits := apptest.VisitsOfEntries(t, true, apptest.EveryRoute)
	table := testserver.ServedRoutes(rig.Served)
	for _, route := range core.RoutesAndEntries(table) {
		name := route.Method + " " + route.Pattern
		response := rig.Serve(walking.Probe(t, rig.Caller, table, route))
		refused := refusedAsApproveOnly(response)
		switch {
		case route.Caller.Kind == core.CallerHostedCI:
			if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
				t.Errorf("%s is a hosted CI route and %s to the approve-only token; want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", name, why)
			}
		case route.CallerIntrospection:
			if response.Code != http.StatusOK {
				t.Errorf("%s is caller introspection and answered the approve-only token %d %s; want 200", name, response.Code, response.Body.String())
			}
		case route.ApproveStates != nil:
		case route.ApproveOnly && refused:
			t.Errorf("%s is on the approve list and refused the approve-only token %s", name, response.Body.String())
		case !route.ApproveOnly && !refused:
			t.Errorf("%s is not on the approve list and answered the approve-only token %d %s; want 403 %s", name, response.Code, response.Body.String(), contracts.DispatchApproveOnlyToken)
		}
		if route.Caller.Kind == core.CallerHostedCI {
			hosted++
		} else if route.ApproveOnly {
			listed++
		} else if route.CallerIntrospection {
			introspection++
		}
		visits.Add(route)
		walked++
	}
	live := rig.Send(t, rig.ApproveOnly, http.MethodGet, core.LiveSocketPatternForTest, nil)
	if !refusedAsApproveOnly(live) {
		t.Errorf("GET %s under the approve-only token = %d %s; want 403 %s", core.LiveSocketPatternForTest, live.Code, live.Body.String(), contracts.DispatchApproveOnlyToken)
	}
	const room = "/ws/doc/00000000-0000-0000-0000-000000000001"
	if document := rig.Send(t, rig.ApproveOnly, http.MethodGet, room, nil); !refusedAsApproveOnly(document) {
		t.Errorf("GET %s under the approve-only token = %d %s; want 403 %s", room, document.Code, document.Body.String(), contracts.DispatchApproveOnlyToken)
	}
	if walked == 0 || listed == 0 {
		t.Fatalf("walked %d rows, %d of them on the approve list; want both above zero", walked, listed)
	}
	t.Logf("walked %d rows of the table (test hooks in), GET %s and GET /ws/doc/{room}: %d on the approve list, %d for caller introspection, %d hosted CI rows the hosted CI resolver refused, %d refused",
		walked, core.LiveSocketPatternForTest, listed, introspection, hosted, walked-listed-introspection-hosted+2)
}

func TestARoomsProcessRefusesALimitedTokenInTheWordsOfTheAPI(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	const room = "/ws/doc/00000000-0000-0000-0000-000000000001"
	const readOnly = "a-read-only-token"
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.Caller.Jkt))
	deps := rig.Deps
	deps.ProcessRoles = rolestest.Of(roles.Rooms)
	mux := http.NewServeMux()
	rooms := apptest.RegisterModules(mux, t.Context(), deps)
	for token, code := range map[string]string{rig.ApproveOnly: contracts.DispatchApproveOnlyToken, readOnly: contracts.DispatchReadOnlyToken} {
		api := rig.Send(t, token, http.MethodGet, room, nil)
		if refusal := apitest.GateRefusalOf(api); api.Code != http.StatusForbidden || refusal.Code != code || refusal.Error == "" {
			t.Fatalf("the API refuses %s %d %s; want 403 %s with its explanation", token, api.Code, api.Body.String(), code)
		}
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, rig.Caller.Presenting(t, http.MethodGet, room, token, nil))
		if answer.Code != http.StatusForbidden || apitest.GateRefusalOf(answer) != apitest.GateRefusalOf(api) {
			t.Errorf("a rooms process refuses %s %d %s; want the API's %s", token, answer.Code, answer.Body.String(), api.Body.String())
		}
	}
	if got, want := dispatchapi.ServerLimitedTokenMessagesForTest(rooms), dispatchapi.ServerLimitedTokenMessagesForTest(rig.Served); got != want {
		t.Errorf("a rooms process refuses limited tokens in the words %+v; want the API's %+v", got, want)
	}
}

// TestAnApproveOnlyTokenIsHeldToTheStatesOfAByStateRoute walks every /api/v2 row the approve list
// names by state, a case of an address included, and sends each state the row declares under the
// approve-only token: it is refused 403 APPROVE_ONLY_TOKEN exactly when the row's states for the
// token leave it out, so a state the list does not give the token cannot be reached by naming it. The
// states are read from each row's union, never listed here. A state the token may not send carries an
// Idempotency-Key, and none of those keys is claimed: the check runs before the keyed layer. A walk
// that sent no state the token may send, or none it may not, fails.
// If this test fails because it is brittle, delete it.
func TestAnApproveOnlyTokenIsHeldToTheStatesOfAByStateRoute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	onlyACase := testserver.OnlyACaseOf(t, rig.Served, http.MethodPut, "/asks/{id}/state")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, onlyACase)
	table := slices.Concat(testserver.ServedRoutes(rig.Served), requestkit.MountRowForTest(onlyACase))
	const keys = "approve-only-state-"
	sent, left := 0, 0
	sentToCases, leftByCases := 0, 0
	visits := apptest.VisitsOfEntries(t, false, func(route core.ApiRouteForTest) bool { return route.ApproveStates != nil })
	for _, route := range core.RoutesAndEntries(table) {
		if route.ApproveStates == nil {
			continue
		}
		path := testserver.ReadOnlyProbePath(route.Pattern)
		for _, state := range slices.Sorted(maps.Keys(route.Body.Arms)) {
			allowed := slices.Contains(route.ApproveStates, state)
			asked := testserver.AtPublicAddress(t, table, route, path, testserver.UnionArmBody(t, route, state))
			request := rig.Caller.Presenting(t, asked.Method, asked.Target, rig.ApproveOnly, asked.Body)
			if !allowed {
				request.Header.Set(contracts.IdempotencyKeyHeader, keys+strconv.Itoa(left+leftByCases))
			}
			response := rig.Serve(request)
			if refusedAsApproveOnly(response) == allowed {
				t.Errorf("%s %s with state %s under the approve-only token = %d %s; refused as approve-only = %v, want %v",
					route.Method, route.Pattern, state, response.Code, response.Body.String(), !allowed, allowed)
			}
			counted := &left
			switch {
			case allowed && route.Ref.Entry:
				counted = &sentToCases
			case allowed:
				counted = &sent
			case route.Ref.Entry:
				counted = &leftByCases
			}
			*counted++
		}
		if !testserver.MadeUp(route) {
			visits.Add(route)
		}
	}
	if sent == 0 || left == 0 || sentToCases == 0 || leftByCases == 0 {
		t.Fatalf("the walk sent %d states the token may send and %d it may not, and to the cases of an address %d and %d; want each above zero",
			sent, left, sentToCases, leftByCases)
	}
	var claimed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key like $1`, keys+"%").Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if claimed != 0 {
		t.Fatalf("the refused states claimed %d idempotency keys; want none", claimed)
	}
}
