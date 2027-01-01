//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// A route with cases takes as_of for a case that answers a past time, whose handler then runs under
// the cut, and which refuses a value that is no time. For another case the route refuses as_of and
// names the cases that take it, and where no case answers a past time as_of is a key that it does
// not declare. It reads the whole query to choose, so it refuses one that does not decode itself.
func TestARouteWithCasesTakesAsOfForTheCasesThatAnswerAPastTime(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, TestHooks: true})
	const (
		asOf    = "2026-01-02T03:04:05.123456789Z"
		wantCut = "2026-01-02T03:04:05.123456Z"
	)
	query := url.Values{core.AsOfParameterForTest: {asOf}}.Encode()
	table := apptest.ReadOnlyTable()
	taken, refused, undeclared := 0, 0, 0
	for _, route := range table {
		var takers []string
		for _, entry := range route.Entries {
			if testserver.RowAnswersAsOf(entry.Route) {
				takers = append(takers, entry.Name)
			}
		}
		for _, entry := range route.Entries {
			name := entry.Name + " of " + route.Method + " " + route.Pattern
			recorder := &apitest.CutRecorder{}
			chain := testserver.ChainOf(t, served, table, route, recorder.Handler)
			send := func(query string) *httptest.ResponseRecorder {
				recorder.Runs = nil
				response := httptest.NewRecorder()
				chain.ServeHTTP(response, testserver.AsOfProbeAt(t, table, entry.Route, query, ""))
				return response
			}
			if present := send(""); present.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{""}) {
				t.Errorf("%s with no as_of answered %d %s with its handler's runs seeing the cuts %q, want one run with no cut",
					name, present.Code, strings.TrimSpace(present.Body.String()), recorder.Runs)
			}
			response := send(query)
			if testserver.RowAnswersAsOf(entry.Route) {
				if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{wantCut}) {
					t.Errorf("%s answers as_of, and answered %d %s with its handler's runs seeing the cuts %q, want one run under the cut %s",
						name, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs, wantCut)
				}
				for _, malformed := range []struct {
					query string
					code  apicode.Code
				}{
					{core.AsOfParameterForTest + "=yesterday", apicode.InvalidAsOf},
					{core.AsOfParameterForTest + "=%zz", apicode.InvalidQuery},
					{core.AsOfParameterForTest + "=" + asOf + ";x", apicode.InvalidQuery},
				} {
					response := send(malformed.query)
					code, _, _, _ := apirefusal.RenderCode(core.ApiRouteRefusalFormForTest(route), malformed.code, 0)
					if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != code || len(recorder.Runs) != 0 {
						t.Errorf("%s answers as_of, and answered the query %q %d %s with %d handler runs, want 400 %s and none",
							name, malformed.query, response.Code, strings.TrimSpace(response.Body.String()), len(recorder.Runs), code)
					}
				}
				taken++
				continue
			}
			refusal, want := apitest.GateRefusalOf(response), apicode.QueryKeyUnknown
			if len(takers) > 0 {
				want = apicode.InvalidQuery
				refused++
			} else {
				undeclared++
			}
			code, _, _, _ := apirefusal.RenderCode(core.ApiRouteRefusalFormForTest(route), want, 0)
			if response.Code != http.StatusBadRequest || refusal.Code != code || len(recorder.Runs) != 0 {
				t.Errorf("%s answers no past time, and a request with as_of answered %d %s with %d handler runs, want 400 %s and none",
					name, response.Code, strings.TrimSpace(response.Body.String()), len(recorder.Runs), code)
			}
			for _, taker := range takers {
				if !strings.Contains(refusal.Error, taker) {
					t.Errorf("%s refuses as_of with %q, which does not name %s, a case that takes it", name, refusal.Error, taker)
				}
			}
		}
	}
	if taken == 0 || refused == 0 || undeclared == 0 {
		t.Fatalf("as_of was taken for %d cases, refused for %d and unknown at %d, want each above zero", taken, refused, undeclared)
	}
}

// A read-only token with a cut is answered at its cut by the case that answers a past time, and
// refused by the other cases, in the name of the address that the token called.
func TestATokenWithACutIsAnsweredByTheCasesThatAnswerAPastTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules, TestHooks: true})
	caller := testserver.NewBrokerCaller(t)
	cut := asof.CutAt(apitest.DatabaseClock(t, rig.Database).Add(-time.Hour))
	token := testserver.ReadOnlyWalkToken{Name: "a token with a cut", Token: "a-cut-token-at-the-cases", Cut: cut.String()}
	token.Credential = testserver.SayCutToken(t, rig, caller, token.Token, cut)
	table := apptest.ReadOnlyTable()
	answered, refused := 0, 0
	for _, route := range table {
		for _, entry := range route.Entries {
			name := entry.Route.Method + " " + entry.Route.Pattern
			recorder := &apitest.CutRecorder{}
			response := httptest.NewRecorder()
			testserver.ChainOf(t, rig.Served, table, route, recorder.Handler).ServeHTTP(response, token.Probe(t, caller, table, entry.Route))
			switch class := cutClassOf(token.Credential, entry.Route); class {
			case cutAnswersAsOf:
				if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{cut.String()}) || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
					t.Errorf("%s answered %d %s with its handler's runs seeing the cuts %q and the header %q, want one run under the cut %s, named in the header",
						name, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs, response.Header().Get(contracts.DispatchAsOfHeader), cut)
				}
				answered++
			case cutNoRead:
				if why := apitest.NotTheGatesRefusal(response, contracts.DispatchReadOnlyToken, ""); why != "" || len(recorder.Runs) != 0 {
					t.Errorf("%s %s with %d handler runs, want 403 %s and none", name, why, len(recorder.Runs), contracts.DispatchReadOnlyToken)
				}
			case cutHoldsNoPast:
				if why := testserver.CutTokenRefusalDifference(response, cut, route.Method+" "+route.Pattern); why != "" || len(recorder.Runs) != 0 {
					t.Errorf("%s %s with %d handler runs, want 403 %s and none", name, why, len(recorder.Runs), contracts.DispatchAsOfTokenNotServed)
				}
				refused++
			}
		}
	}
	if answered == 0 || refused == 0 {
		t.Fatalf("%d cases answered the token and %d refused it, want each above zero", answered, refused)
	}
}
