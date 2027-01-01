//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// TestRouteDeclarationsMarkWhatEachRouteAnswers serves each route api.RouteDeclarations lists through its
// own chain and reads each mark from the answers: every limited token is let through on a
// caller-introspection route, a malformed as_of is refused as malformed only where the route
// answers as_of, a limited token's refusal of a write names the invocation's steps only where
// the write takes a request key, and a person's repeat of a keyed write that its handler refused
// runs the handler again only where the route releases refusals.
func TestRouteDeclarationsMarkWhatEachRouteAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	limited := []struct {
		token   string
		refusal apicode.Code
	}{
		{"results-only", apicode.ResultsOnlyToken},
		{"approve-only", apicode.ApproveOnlyToken},
		{"deploys-only", apicode.DeploysOnlyToken},
	}
	rig.Broker.Says("results-only", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject))
	rig.Broker.Says("approve-only", apitest.ApproveOnlyAnswer(caller.Jkt))
	rig.Broker.Says("deploys-only", apitest.DeploysOnlyToken(caller.Jkt))
	rig.Broker.Says("person", apitest.PersonScopedTokenAnswer(caller.Jkt))
	served := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		served[route.Method+" "+route.Pattern] = route
	}
	kinds := map[string]string{}
	for _, entry := range api.ServerRouteIndexV2ForTest(rig.Served) {
		kinds[entry.Method+" "+entry.Path] = entry.Kind
	}
	serve := func(route core.ApiRouteForTest, token, query string, header http.Header) (*httptest.ResponseRecorder, int) {
		t.Helper()
		recorder := &apitest.CutRecorder{}
		route.Handler = recorder.Handler
		request := caller.Presenting(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern)+query, token, testserver.RouteProbePayload(route))
		for name, values := range header {
			request.Header[name] = values
		}
		mux := http.NewServeMux()
		mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.Served, route))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response, len(recorder.Runs)
	}
	refused := func(response *httptest.ResponseRecorder, status int, codes ...apicode.Code) bool {
		code := apitest.GateRefusalOf(response).Code
		return response.Code == status && slices.ContainsFunc(codes, func(want apicode.Code) bool { return apitest.AnswersCode(code, want) })
	}
	asOf := "?" + url.Values{core.AsOfParameterForTest: {apitest.MalformedAsOf}}.Encode()
	repeatRefused := func(route core.ApiRouteForTest, index int) (runs int) {
		t.Helper()
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			runs++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":"refused by the route-declarations probe"}`))
		}
		key := fmt.Sprintf("route-declarations-repeat-%d", index)
		for range 2 {
			request := caller.Presenting(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern), "person", testserver.RouteProbePayload(route))
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			mux := http.NewServeMux()
			mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.Served, route))
			mux.ServeHTTP(httptest.NewRecorder(), request)
			if runs == 0 {
				return 0
			}
		}
		return runs
	}

	declarations := api.RouteDeclarations()
	var introspecting, answering, gateAlone, keyed, unkeyed, releasing, keeping, unreached int
	for index, row := range declarations {
		name := row.Method + " " + row.Path
		route, held := served[name]
		if !held {
			t.Errorf("api.RouteDeclarations lists %s, which the server does not serve", name)
			continue
		}
		write := row.Method != http.MethodGet
		admitted, judged, takesKey := 0, false, false
		for _, token := range limited {
			header := http.Header{}
			if write {
				header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("route-declarations-%s-%d", token.token, index))
				header.Set(contracts.DispatchInvocationIDHeader, "route-declarations")
				header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
			}
			response, _ := serve(route, token.token, "", header)
			if !refused(response, http.StatusForbidden, token.refusal) {
				admitted++
				continue
			}
			if write && !judged {
				var members map[string]json.RawMessage
				if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
					t.Fatalf("%s refused %s with a body that is no JSON object: %v: %s", name, token.token, err, response.Body)
				}
				form := apirefusal.V2
				if apirefusal.IsProblem(response.Header()) {
					form = apirefusal.V2Problem
				}
				_, takesKey = members[apirefusal.InvocationStepsMember(form)]
				judged = true
			}
		}
		if introspects := admitted == len(limited); introspects != row.CallerIntrospection {
			t.Errorf("%s let %d of the %d limited tokens through, and api.RouteDeclarations marks caller_introspection=%t", name, admitted, len(limited), row.CallerIntrospection)
		} else if introspects {
			introspecting++
		}

		response, _ := serve(route, "person", asOf, nil)
		answers, told := refused(response, http.StatusBadRequest, apicode.InvalidAsOf), refused(response, http.StatusBadRequest, apicode.InvalidAsOf, apicode.AsOfNotServed, apicode.QueryKeyUnknown)
		if !told {
			recorder, gated := &apitest.CutRecorder{}, httptest.NewRecorder()
			request := core.AdmitCaller(httptest.NewRequest(route.Method, testserver.ReadOnlyProbePath(route.Pattern)+asOf, nil), core.ResolvedCaller{Human: true})
			api.ServerAsOfGateForTest(rig.Served, route, recorder.Handler)(gated, request)
			answers = refused(gated, http.StatusBadRequest, apicode.InvalidAsOf)
			if !answers && !refused(gated, http.StatusBadRequest, apicode.AsOfNotServed) && len(recorder.Runs) != 1 {
				t.Errorf("%s answered a person's malformed as_of %d %s through its chain and %d %s through its as_of gate alone, neither of which says whether it answers as_of",
					name, response.Code, strings.TrimSpace(response.Body.String()), gated.Code, strings.TrimSpace(gated.Body.String()))
				continue
			}
			gateAlone++
		}
		if answers != row.AnswersAsOf {
			t.Errorf("%s answered a malformed as_of %d %s, and api.RouteDeclarations marks answers_as_of=%t", name, response.Code, strings.TrimSpace(response.Body.String()), row.AnswersAsOf)
		} else if answers {
			answering++
		}

		if !write {
			if row.NoRequestKey || row.ReleasesRefusals {
				t.Errorf("%s is no write, and api.RouteDeclarations marks no_request_key=%t and releases_refusals=%t", name, row.NoRequestKey, row.ReleasesRefusals)
			}
			continue
		}
		if kinds[name] == "" && !row.NoRequestKey {
			continue
		}
		if !judged {
			response, runs := serve(route, "person", "", http.Header{contracts.IdempotencyKeyHeader: {strings.Repeat("k", contracts.IdempotencyKeyMax+1)}})
			switch {
			case refused(response, http.StatusBadRequest, apicode.KeyInvalid):
				takesKey = true
			case runs != 1:
				t.Errorf("%s answered a malformed %s %d %s without running its handler, and no limited token was refused there, so nothing says whether it takes a key",
					name, contracts.IdempotencyKeyHeader, response.Code, strings.TrimSpace(response.Body.String()))
				continue
			}
		}
		if takesKey == row.NoRequestKey {
			t.Errorf("%s takes a request key: %t, and api.RouteDeclarations marks no_request_key=%t", name, takesKey, row.NoRequestKey)
		} else if takesKey {
			keyed++
		} else {
			unkeyed++
		}
		if !takesKey {
			if row.ReleasesRefusals {
				t.Errorf("%s takes no request key, and api.RouteDeclarations marks releases_refusals=true", name)
			}
			continue
		}
		switch runs := repeatRefused(route, index); {
		case runs == 0 && row.ReleasesRefusals:
			t.Errorf("%s did not run its handler for a person's keyed request, so nothing says whether its key keeps a refusal, and api.RouteDeclarations marks releases_refusals=true", name)
		case runs == 0:
			unreached++
		case (runs == 2) != row.ReleasesRefusals:
			t.Errorf("%s ran its handler %d times for a refused keyed request and its repeat, and api.RouteDeclarations marks releases_refusals=%t", name, runs, row.ReleasesRefusals)
		case runs == 2:
			releasing++
		default:
			keeping++
		}
	}
	if introspecting == 0 || answering == 0 || keyed == 0 || unkeyed == 0 || releasing == 0 || keeping == 0 {
		t.Fatalf("of %d declared routes, %d let every limited token through, %d answer as_of, %d writes take a key and %d take none, %d keyed writes run a repeat of a refusal again and %d replay it; want some of each",
			len(declarations), introspecting, answering, keyed, unkeyed, releasing, keeping)
	}
	t.Logf("%d declared routes: %d caller-introspection, %d answering as_of, %d whose chain refused the person before its as_of gate read as_of, %d keyed and %d unkeyed writes; of the keyed writes %d ran a repeat of a refusal again, %d replayed it and %d did not run the person's request",
		len(declarations), introspecting, answering, gateAlone, keyed, unkeyed, releasing, keeping, unreached)
}
