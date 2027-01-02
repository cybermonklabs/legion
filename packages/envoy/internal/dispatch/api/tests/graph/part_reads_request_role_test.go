//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheReadsOfPartsKeepTheirIndexesUnderRowPolicies asks each route that reads a part of a comment or of a question, the
// search among them, as the tables' owner and as the role of requests, which the row policies hold. Both get the same answer,
// and the second searches text_editions, and comments by the part that they answer, with each index that the owner's plan uses.
func TestTheReadsOfPartsKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Embedder: embedder, SearchItemsWorkerRuns: true})
	routes := newLinkReadRoutes(t, handler, database, deps, embedder)
	apitest.DrainSearchItems(t, t.Context(), database)
	requests := testserver.RoutesOnRequests(t, database, served, "GET /api/v2/comments/{id}", "GET /api/v1/comments/{id}/history",
		"GET /api/v2/comments/{id}/corrections", "GET /api/v1/issues/{key}/comments", "GET /api/v1/references", "GET /api/v1/search")
	judged, sent := storetest.WithOwnRequestStatements(t.Context())
	answer := func(ctx context.Context, by http.Handler, route linkReadRoute) any {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, route.route, nil).WithContext(ctx)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		by.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: status=%d body=%s", route.read, route.route, response.Code, response.Body.String())
		}
		var answer any
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: decode the answer of GET %s: %v", route.read, route.route, err)
		}
		if fields, ok := answer.(map[string]any); ok {
			delete(fields, "took_ms")
			delete(fields, "search_id")
		}
		return answer
	}
	for _, route := range routes.parts {
		if strings.Contains(route.route, "include=blocks") {
			// It also reads which parts wait for their vector, from a queue that no request may read.
			continue
		}
		want := answer(t.Context(), handler, route)
		if got := answer(judged, requests, route); !reflect.DeepEqual(got, want) {
			t.Errorf("%s, as the role of requests: %v, want the owner's answer, %v", route.read, got, want)
		}
	}
	for _, fault := range sent.LostIndexes(t, refstest.EditionsToSearch) {
		if fault.Table == "text_editions" || slices.Contains(fault.Without, "replies_to_block") {
			t.Error(fault)
		}
	}
}
