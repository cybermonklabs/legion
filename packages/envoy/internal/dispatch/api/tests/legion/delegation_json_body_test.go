//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestADelegatedBodyIsOneJSONValue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "One JSON value")
	operations := delegationOperations("/api/v2", rig.Scene(t, own))
	operationOf := func(route core.ApiRouteForTest) (operation apitest.DelegationOperation, values core.StepPathForTest) {
		mux := http.NewServeMux()
		mux.HandleFunc(route.Method+" "+route.Pattern, func(_ http.ResponseWriter, r *http.Request) {
			values = core.StepPathForTest{}
			for _, name := range core.PatternWildcards(route.Pattern) {
				values[name] = r.PathValue(name)
			}
		})
		for _, operation := range operations {
			if mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(operation.Method, operation.Path, nil)); values != nil {
				return operation, values
			}
		}
		return apitest.DelegationOperation{}, nil
	}
	class := apitest.CredentialClass{Name: "delegated", Request: func(t *testing.T, method, path string, body any) *http.Request {
		return rig.Caller.Presenting(t, method, path, rig.Token, body)
	}}
	sent := 0
	send := func(t *testing.T, operation apitest.DelegationOperation, body string, length int64) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, operation.Method, operation.Path, rig.Token, nil)
		request.Header.Set("Content-Type", "application/json")
		sent++
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("json-body-end-%d", sent))
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), length
		return rig.Serve(request)
	}
	walked, table := 0, apptest.ReadOnlyTable()
	for _, route := range core.RoutesAndEntries(table) {
		if route.Version != core.ApiV2ForTest || route.Delegation == "" {
			continue
		}
		walked++
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			operation, values := operationOf(route)
			if values == nil {
				t.Fatal("no operation of the fixture reaches this route")
			}
			requireCheck := func(what, body, code string) {
				t.Helper()
				advice := testserver.DirectStepAdvice(t, rig.BrokerTokenRig, class, *requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{
					Route: &route, Path: operation.Path, Values: values, Body: []byte(body),
				}))
				if advice.Step.Verdict == "allowed" || advice.Step.Code != code {
					t.Errorf("the capability check of %s = %s; want the route's refusal %s", what, advice.Raw, code)
				}
			}
			members := maps.Clone(operation.Body)
			if members == nil {
				members = map[string]any{}
			}
			members["unlisted"] = true
			encoded := func(body any) string {
				t.Helper()
				text, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return string(text)
			}
			asked := testserver.AtPublicAddress(t, table, route, operation.Path, members)
			whole, sentWhole := encoded(members), encoded(asked.Body)
			called := operation
			called.Method, called.Path = asked.Method, asked.Target
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, "the body alone", send(t, called, sentWhole, int64(len(sentWhole))))
			requireCheck("the body alone", whole, apitest.DelegationOnlyCode)
			bodies := []struct{ Name, checked, sent string }{{Name: "no value"}, {"a list", "[]", "[]"}}
			for _, tail := range apitest.JSONBodyTails() {
				bodies = append(bodies, struct{ Name, checked, sent string }{tail.Name, whole + tail.Text, sentWhole + tail.Text})
			}
			for _, row := range bodies {
				body := row.sent
				requireCheck(row.Name, row.checked, "INVALID_JSON")
				for _, length := range []int64{int64(len(body)), -1} {
					response := send(t, called, body, length)
					if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != "INVALID_JSON" {
						t.Errorf("%s, content length %d = %d %s; want 400 INVALID_JSON", row.Name, length, response.Code, response.Body.String())
					}
				}
			}
			delegationUnchanged(t, rig, before, "a body that is not one JSON value")
		})
	}
	if walked == 0 {
		t.Fatal("the route table holds no route to walk")
	}
}
