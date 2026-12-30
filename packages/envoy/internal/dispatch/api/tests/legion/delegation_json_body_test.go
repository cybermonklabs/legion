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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestADelegatedBodyIsOneJSONValue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "One JSON value")
	operations := delegationOperations("/api/v2", rig.Scene(t, own))
	operationOf := func(route core.ApiRouteForTest) (apitest.DelegationOperation, bool) {
		mux := http.NewServeMux()
		mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		for _, operation := range operations {
			if _, pattern := mux.Handler(httptest.NewRequest(operation.Method, operation.Path, nil)); pattern != "" {
				return operation, true
			}
		}
		return apitest.DelegationOperation{}, false
	}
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
	for _, route := range testserver.ReadOnlyTable() {
		if route.Version != core.ApiV2ForTest || route.Delegation == "" {
			continue
		}
		walked++
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			operation, found := operationOf(route)
			if !found {
				t.Fatal("no operation of the fixture reaches this route")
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
			for _, tail := range append(apitest.JSONBodyTails(), apitest.JSONBodyTail{Name: "no value"}) {
				body := whole + tail.Text
				if tail.Text == "" {
					body = ""
				}
				for _, length := range []int64{int64(len(body)), -1} {
					response := send(t, operation, body, length)
					if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != "INVALID_JSON" {
						t.Errorf("%s, content length %d = %d %s; want 400 INVALID_JSON", tail.Name, length, response.Code, response.Body.String())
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
