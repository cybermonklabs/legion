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
	scene := rig.Scene(t, own)
	operations := append(delegationOperations("/api/v2", scene), apitest.DelegationOperation{
		Name: "direct post reply", Method: http.MethodPost, Path: "/api/v2/comments/" + scene.Conversation + "/direct-replies",
		Kind: "comment", Event: "comment.answered", Body: map[string]any{"attempt": 1, "body": "The subject's conversation answer."},
	})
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
	walked := 0
	for _, route := range apptest.ReadOnlyTable() {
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
			encoded, err := json.Marshal(members)
			if err != nil {
				t.Fatal(err)
			}
			whole := string(encoded)
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, "the body alone", send(t, operation, whole, int64(len(whole))))
			requireCheck("the body alone", whole, apitest.DelegationOnlyCode)
			bodies := []apitest.JSONBodyTail{{Name: "no value"}, {Name: "a list", Text: "[]"}}
			for _, tail := range apitest.JSONBodyTails() {
				bodies = append(bodies, apitest.JSONBodyTail{Name: tail.Name, Text: whole + tail.Text})
			}
			for _, row := range bodies {
				body := row.Text
				requireCheck(row.Name, body, "INVALID_JSON")
				for _, length := range []int64{int64(len(body)), -1} {
					response := send(t, operation, body, length)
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
