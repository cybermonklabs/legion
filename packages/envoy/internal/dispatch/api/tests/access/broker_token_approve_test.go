//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type approveTestToken struct {
	name   string
	token  string
	answer ciphertoken.Introspection
	code   string
	scope  string
}

func approveTestTokens(jkt string) []approveTestToken {
	return []approveTestToken{
		{"a person-scoped broker token", "a-person-scoped-token", apitest.PersonScopedTokenAnswer(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a consented broker token", "a-consented-token", apitest.ConsentedToken(jkt, model.ScopePerson), apicode.OAuthScopeRequired.V1Name(), model.ScopeApprove},
		{"a named broker token", "a-named-token", apitest.LiveNamedToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a service-only broker token", "a-service-only-token", apitest.ServiceOnlyToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a job's named broker token", "a-job-named-token", apitest.LiveJobNamedToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a job's public broker token", "a-job-public-token", apitest.LiveJobPublicToken(jkt), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson},
		{"a read-only broker token", "a-read-only-token", apitest.ReadOnlyToken(jkt), contracts.DispatchReadOnlyToken, ""},
	}
}

func TestNoBrokerTokenGetsApprove(t *testing.T) {
	t.Parallel()
	credentials, rig := testserver.NewCredentialRelayRig(t, apptest.RegisterModules)
	caller := testserver.NewBrokerCaller(t)
	tokens := approveTestTokens(caller.Jkt)
	for _, token := range tokens {
		rig.Broker.Says(token.token, token.answer)
	}

	table, rows := testserver.ServedRoutes(rig.Served), testserver.ApproveRows(rig.Served)
	names := make([]string, 0, len(rows))
	for _, route := range rows {
		names = append(names, route.Method+" "+route.Pattern)
	}
	for _, want := range []string{
		"POST /api/v1/credential-requests/{id}/approve",
		"PUT /api/v2/credential-requests/{id}/state",
		"PATCH /api/v2/me/credential-requests/{id}",
		"GET /api/v2/me/credential-requests",
		"DELETE /api/v2/machine-logins/{id}",
		"POST /api/v1/me/agent-tokens",
		"POST /api/v2/me/agent-tokens",
		"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
	} {
		if !slices.Contains(names, want) {
			t.Fatalf("the route table's approve rows %v do not hold %s: the walk below cannot hold it to the rule", names, want)
		}
	}
	t.Logf("the route table names approve on %d rows: %v", len(rows), names)
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(rig.Served).TestHooks.Enabled, testserver.NamesApprove)

	for _, route := range rows {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			asked := testserver.AtPublicAddress(t, table, route, apitest.RouteProbePath(route.Pattern), testserver.ApproveProbeBody(t, route))
			before := credentials.Calls
			for _, token := range tokens {
				if route.Method == http.MethodGet && token.code == contracts.DispatchReadOnlyToken {
					token.code = apicode.OAuthScopeRequired.V1Name()
				}
				response := rig.Serve(testserver.PresentApproveProbe(caller.Presenting(t, asked.Method, asked.Target, token.token, asked.Body), route))
				refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
				if response.Code != http.StatusForbidden || refusal.Code != token.code {
					t.Fatalf("%s %s under %s = %d %s, want 403 %s", route.Method, route.Pattern, token.name,
						response.Code, response.Body.String(), token.code)
				}
				if token.scope == "" {
					continue
				}
				if challenge := response.Header().Get("WWW-Authenticate"); !strings.Contains(refusal.Error, token.scope) ||
					challenge != core.InsufficientScopeChallengeForTest(token.scope) {
					t.Fatalf("%s %s under %s refused %q with challenge %q, want the %s scope named in both",
						route.Method, route.Pattern, token.name, refusal.Error, challenge, token.scope)
				}
			}
			if reached := credentials.Calls - before; reached != 0 {
				t.Fatalf("%s %s: the broker tokens' requests reached the secrets broker %d times, want none", route.Method, route.Pattern, reached)
			}
			browser := rig.Serve(testserver.PresentApproveProbe(apitest.WithPerson(apitest.BrokerRequest(t, asked.Method, asked.Target, asked.Body, "", ""), apitest.BrokerTestPerson), route))
			if refused, why := testserver.AuthRefusal(browser, route.Caller); refused {
				t.Fatalf("%s %s refuses %s's browser session with %s: %s", route.Method, route.Pattern, apitest.BrokerTestPerson, why, browser.Body.String())
			}
			visits.Add(route)
		})
	}
}

func TestABoxSignInsApproveTokenActsWithPersonAndApproveAndNeverP0(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "confirmed-box-sign-in"
	rig.Broker.Says(token, apitest.SignInApproveAnswer(caller.Jkt))
	for _, path := range []string{"/api/v1/whoami", "/api/v2/me"} {
		t.Run(path, func(t *testing.T) {
			response := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
			got := apitest.DecodeBody[apitest.WhoamiAnswer](t, response).Scopes
			slices.Sort(got)
			if response.Code != http.StatusOK || !slices.Equal(got, []string{model.ScopeApprove, model.ScopePerson}) {
				t.Fatalf("%s under a confirmed box sign-in = %d %s, want 200 with person and approve alone", path, response.Code, response.Body.String())
			}
		})
	}
	t.Run("credential", func(t *testing.T) {
		actor, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
		if err != nil || actor.Credential == nil || !actor.Credential.SignInApprove || actor.Credential.ApproveOnly {
			t.Fatalf("actor's credential = %+v, %v; want SignInApprove and not ApproveOnly", actor.Credential, err)
		}
	})
	t.Run("review", func(t *testing.T) {
		issue := apitest.CreateInteractionIssue(t, rig.Handler, "APR", "Review from a confirmed box", "A spec")
		path := apitest.VersionReviewPath(issue.PrimaryArtifactID, "1")
		response := rig.Serve(caller.Presenting(t, http.MethodPost, path, token, map[string]any{"state": "approved"}))
		if response.Code != http.StatusCreated {
			t.Fatalf("review under a confirmed box sign-in = %d %s, want 201", response.Code, response.Body.String())
		}
		if reviews := apitest.ListReviews(t, rig.Handler, issue.PrimaryArtifactID); len(reviews) != 1 ||
			reviews[0].State != "approved" || reviews[0].Version != 1 || reviews[0].Actor.ID != apitest.BrokerTestPerson {
			t.Fatalf("stored reviews = %+v, want one approval of version 1 by the sign-in's person", reviews)
		}
	})
	t.Run("p0 write", func(t *testing.T) {
		issue := apitest.CreateInteractionIssue(t, rig.Handler, "APW", "Priority from a confirmed box", "A spec")
		testserver.AssertScopeRefused(t, "a priority change by the confirmed box sign-in",
			rig.Serve(caller.Presenting(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, token, map[string]any{"priority": 0})),
			model.ScopeP0)
	})
}

func TestNoJobTokenReachesARowThatNeedsAPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	caller := testserver.NewBrokerCaller(t)
	tokens := []struct {
		name, token string
		answer      ciphertoken.Introspection
	}{
		{"a job's named token", "a-job-named-token", apitest.LiveJobNamedToken(caller.Jkt)},
		{"a job's public token", "a-job-public-token", apitest.LiveJobPublicToken(caller.Jkt, "PRIV")},
	}
	for _, token := range tokens {
		rig.Broker.Says(token.token, token.answer)
	}
	needsAPerson := func(route core.ApiRouteForTest) bool {
		return slices.Contains(requestkit.CallerRuleScopesForTest(route.Caller), model.ScopePerson)
	}
	visits := apptest.VisitsOfEntries(t, true, needsAPerson)
	probed, table := 0, testserver.ServedRoutes(rig.Served)
	for _, route := range core.RoutesAndEntries(table) {
		if !needsAPerson(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		probed++
		t.Run(name, func(t *testing.T) {
			var body any
			if route.Method != http.MethodGet {
				body = testserver.RouteProbePayload(route)
			}
			asked := testserver.AtPublicAddress(t, table, route, apitest.RouteProbePath(route.Pattern), body)
			for _, token := range tokens {
				response := rig.Serve(caller.Presenting(t, asked.Method, asked.Target, token.token, asked.Body))
				refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
				if response.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
					t.Fatalf("%s under %s = %d %s, want 403 %s", name, token.name, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
				}
				if challenge := response.Header().Get("WWW-Authenticate"); !strings.Contains(refusal.Error, model.ScopePerson) ||
					challenge != core.InsufficientScopeChallengeForTest(model.ScopePerson) {
					t.Fatalf("%s under %s refused %q with challenge %q, want the %s scope named in both",
						name, token.name, refusal.Error, challenge, model.ScopePerson)
				}
			}
			visits.Add(route)
		})
	}
	if probed == 0 {
		t.Fatal("no route's caller rule implies person: the walk held nothing to the rule")
	}
	t.Logf("%d routes' caller rules imply person", probed)
}
