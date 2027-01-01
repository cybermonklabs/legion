//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheSightJudgePassesUnreadEachCallerTheGatePasses(t *testing.T) {
	t.Parallel()
	const (
		accountSubject = "system:serviceaccount:stores:membership"
		unlisted       = "system:serviceaccount:stores:unlisted"
		missing        = "MISSING"
		rosterReader   = "roster-reader"
	)
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Admins: []string{apitest.AccessAdmin}, AccessAccounts: []core.ServiceSubject{{Subject: accountSubject}}, PrivacyStores: testserver.PrivacyTestStores(),
		ExclusionRosterReaders: map[string]string{missing: rosterReader},
	})
	mounted := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(served) {
		mounted[route.Method+" "+route.Pattern] = route
	}
	routeOf := func(name, auth string, reaches func(core.ApiRouteForTest) bool) core.ApiRouteForTest {
		route, held := mounted[name]
		if !held || requestkit.CallerRuleAuthForTest(route.Caller) != auth || !reaches(route) || route.Sight != core.SightPathForTest {
			t.Fatalf("%s is not mounted as this test reads it: held %v, %+v", name, held, route)
		}
		return route
	}
	privacy := routeOf("GET /api/v2"+access.ProjectPrivacyStatePatternForTest, "any", func(route core.ApiRouteForTest) bool {
		return route.PrivacyStoresReach && !route.AdminsReach && !route.AccessAccountsReach
	})
	access := routeOf("GET /api/v2/projects/{key}/access", "any", func(route core.ApiRouteForTest) bool {
		return route.AdminsReach && !route.PrivacyStoresReach && !route.AccessAccountsReach
	})
	membership := routeOf("GET /api/v2/projects/{key}/membership", "bearer", func(route core.ApiRouteForTest) bool {
		return route.AccessAccountsReach && !route.PrivacyStoresReach && !route.AdminsReach
	})
	roster := routeOf("GET /api/v2/projects/{key}/exclusion-roster", "any", func(route core.ApiRouteForTest) bool {
		return route.Caller.Kind == core.CallerExclusionRosterReaderForTest && !route.AdminsReach && !route.PrivacyStoresReach && !route.AccessAccountsReach
	})
	broker := func(name string) model.Actor {
		return model.Actor{Service: &name, Credential: &model.Credential{ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone, Session: name}}
	}
	service := func(subject string) model.Actor {
		return model.Actor{Service: &subject, Credential: core.ServiceAccountCredentialForTest}
	}
	person := func(login string) model.Actor {
		return model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true}
	}
	partial := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PHASE"}}
	administrator := partial
	administrator.Person = apitest.AccessAdmin
	for _, row := range []struct {
		name   string
		route  core.ApiRouteForTest
		actor  model.Actor
		human  bool
		viewer model.Viewer
		passes bool
	}{
		{"a person signed in on a route only a bearer reaches", membership, person(apitest.BrokerTestPerson), true, partial, true},
		{"a person signed in on a route any caller reaches", privacy, person(apitest.BrokerTestPerson), true, partial, false},
		{"a listed privacy store on a route privacy stores reach", privacy, service(apitest.PrivacyTestStoreSubject), false, partial, true},
		{"an unlisted service account on that route", privacy, service(unlisted), false, partial, false},
		{"a listed privacy store on a route privacy stores do not reach", membership, service(apitest.PrivacyTestStoreSubject), false, partial, false},
		{"a caller whose viewer sees every row", privacy, service(unlisted), false, model.Viewer{Open: true}, true},
		{"an administrator signed in on a project's access record", access, person(apitest.AccessAdmin), true, administrator, true},
		{"an administrator signed in on a route administrators do not reach", privacy, person(apitest.AccessAdmin), true, administrator, false},
		{"a listed access account on a project's membership answer", membership, service(accountSubject), false, partial, true},
		{"a listed access account on a route access accounts do not reach", privacy, service(accountSubject), false, partial, false},
		{"the service of a project's exclusion roster on that roster", roster, broker(rosterReader), false, partial, true},
		{"another read-only service on that roster", roster, broker("other-reader"), false, partial, false},
		{"the service of a project's exclusion roster on another route of the project", privacy, broker(rosterReader), false, partial, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequest(row.route.Method, strings.Replace(row.route.Pattern, "{key}", missing, 1), nil)
			request.SetPathValue("key", missing)
			if !row.human {
				request.Header.Set("Authorization", "Bearer sight-probe")
			}
			request = core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: row.actor, Human: row.human}))
			request = request.WithContext(core.WithHeldViewerForTest(request.Context(), row.viewer))
			gatePasses := false
			response := httptest.NewRecorder()
			api.ServerHoldToSightClassForTest(served, row.route, func(http.ResponseWriter, *http.Request) { gatePasses = true })(response, request)
			if !gatePasses && (response.Code != http.StatusNotFound || apitest.GateRefusalOf(response).Code != apicode.ProjectNotFound.Name()) {
				t.Fatalf("the gate answered %d %s, want it to pass the caller on or refuse the project's row 404 %s",
					response.Code, response.Body.String(), apicode.ProjectNotFound.Name())
			}
			if gatePasses != row.passes {
				t.Errorf("the gate passes the caller on without reading the project's row: %v, want %v", gatePasses, row.passes)
			}
			route := row.route
			caller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: row.actor, Human: row.human, Credential: row.actor.Credential, Viewer: row.viewer})
			judged, err := api.ServerJudgeSightForTest(served, context.Background(), database.Pool, caller, core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{"key": missing}}), nil)
			switch {
			case err != nil:
				t.Fatalf("the judge's sight step: %v", err)
			case requestkit.LayerJudgementRefusalForTest(&judged) != nil || requestkit.LayerJudgementInputRefusalForTest(&judged) != nil || requestkit.LayerJudgementUnreadInHandlerForTest(&judged) || requestkit.LayerJudgementAtCallForTest(&judged) != nil:
				t.Fatalf("the judge's sight step answered refusal %v, input refusal %v, unread in the handler %v, at-call %v",
					requestkit.LayerJudgementRefusalForTest(&judged), requestkit.LayerJudgementInputRefusalForTest(&judged), requestkit.LayerJudgementUnreadInHandlerForTest(&judged), requestkit.LayerJudgementAtCallForTest(&judged))
			case requestkit.LayerJudgementMarkedForTest(&judged) == nil:
				t.Fatal("the judge's sight step answered no context for the step to go on with")
			}
			if judgePasses := !requestkit.LayerJudgementUnreadableForTest(&judged); judgePasses != row.passes {
				t.Errorf("the judge's sight step passes the caller without reading the project's row: %v, want %v", judgePasses, row.passes)
			}
		})
	}
}
