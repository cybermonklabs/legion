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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestADelegatedBodyIsOneJSONValue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRigOn(t, nil, testserver.TestServerOptions{Register: apptest.RegisterModules})
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "One JSON value")
	scene := rig.Scene(t, own)
	operations := append(delegationOperations("/api/v2", scene), apitest.DelegationOperation{
		Name: "direct post reply", Method: http.MethodPost, Path: "/api/v2/comments/" + scene.Conversation + "/direct-replies",
		Kind: "comment", Event: "comment.answered", Body: map[string]any{"attempt": 1, "body": "The subject's conversation answer."},
	})
	operationOf := func(route core.ApiRouteForTest) (operation apitest.DelegationOperation, reached bool) {
		mux := http.NewServeMux()
		mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) { reached = true })
		for _, operation := range operations {
			if mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(operation.Method, operation.Path, nil)); reached {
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
	delegates := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2ForTest && route.Delegation != ""
	}
	visits := apptest.VisitsOfEntries(t, true, delegates)
	table := apptest.ReadOnlyTable()
	for _, route := range core.RoutesAndEntries(table) {
		if !delegates(route) {
			continue
		}
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			operation, reached := operationOf(route)
			if !reached {
				t.Fatal("no operation of the fixture reaches this route")
			}
			members := maps.Clone(operation.Body)
			if members == nil {
				members = map[string]any{}
			}
			members["unlisted"] = true
			asked := testserver.AtPublicAddress(t, table, route, operation.Path, members)
			operation.Method, operation.Path = asked.Method, asked.Target
			encoded, err := json.Marshal(asked.Body)
			if err != nil {
				t.Fatal(err)
			}
			whole := string(encoded)
			want := apicode.InvalidJSON.Name()
			if route.Ref.NamesOperation() {
				want = apicode.InvalidInput.Name()
			}
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, "the body alone", send(t, operation, whole, int64(len(whole))))
			bodies := []apitest.JSONBodyTail{{Name: "no value"}, {Name: "a list", Text: "[]"}}
			for _, tail := range apitest.JSONBodyTails() {
				bodies = append(bodies, apitest.JSONBodyTail{Name: tail.Name, Text: whole + tail.Text})
			}
			for _, row := range bodies {
				body := row.Text
				for _, length := range []int64{int64(len(body)), -1} {
					response := send(t, operation, body, length)
					if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != want {
						t.Errorf("%s, content length %d = %d %s; want 400 %s", row.Name, length, response.Code, response.Body.String(), want)
					}
				}
			}
			delegationUnchanged(t, rig, before, "a body that is not one JSON value")
			visits.Add(route)
		})
	}
}
