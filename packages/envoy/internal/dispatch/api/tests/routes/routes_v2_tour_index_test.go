//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func TestTheV2RouteIndexReadsItsPageThroughTheDecoder(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	read := func(target string) requestkit.RouteIndexV2ForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[requestkit.RouteIndexV2ForTest](t, response)
	}
	whole := read("/api/v2")
	if whole.Total < 3 || len(whole.Items) != whole.Total || whole.Limit != whole.Total || whole.Offset != 0 {
		t.Fatalf("the whole index answered total %d, %d items, limit %d, offset %d: want every route, limit the whole list",
			whole.Total, len(whole.Items), whole.Limit, whole.Offset)
	}
	if whole.Docs != "skill://using-dispatch" {
		t.Errorf("GET /api/v2 docs = %q, want skill://using-dispatch", whole.Docs)
	}
	paged := read("/api/v2?limit=2&offset=1")
	if paged.Total != whole.Total || paged.Limit != 2 || paged.Offset != 1 ||
		!slices.EqualFunc(paged.Items, whole.Items[1:3], func(left, right core.RouteIndexV2EntryForTest) bool {
			return left.Path == right.Path && left.Method == right.Method
		}) {
		t.Fatalf("the page at limit 2, offset 1 answered %+v, want routes 2 and 3 of %d", requestkit.RouteIndexV2PageForTest(&paged), whole.Total)
	}
	past := read("/api/v2?offset=100000")
	if past.Total != whole.Total || past.Items == nil || len(past.Items) != 0 {
		t.Fatalf("a page past the end answered %d items (nil %v), want an empty list", len(past.Items), past.Items == nil)
	}
	for _, refusal := range []struct{ target, code string }{
		{"/api/v2?limit=0", "INVALID_LIMIT"},
		{"/api/v2?offset=-1", "INVALID_OFFSET"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, refusal.target, nil, "")
		if refused, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || refused != refusal.code {
			t.Errorf("GET %s: %d %s, want 400 %s", refusal.target, response.Code, response.Body.String(), refusal.code)
		}
	}
}

func TestTheV2IndexAndDocumentStateTheBoundsOfEveryList(t *testing.T) {
	t.Parallel()
	entries := map[string]core.RouteIndexV2EntryForTest{}
	for _, entry := range requestkit.RouteIndexV2EntriesForTest(requestkit.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))))) {
		entries[entry.Method+" "+entry.Path] = entry
	}
	asks := entries["GET /api/v2/asks"].List
	if asks == nil || asks.DefaultLimit == nil || *asks.DefaultLimit != 50 || asks.MaxLimit == nil || *asks.MaxLimit != 200 || asks.MinLimit != 1 {
		t.Fatalf("GET /api/v2/asks's index entry states the bounds %+v, want default 50, max 200, min 1", asks)
	}
}

// TestTheV2IndexListsTheQueryKeysEachRouteReads holds each entry's query to the keys its route reads:
// a client finds there whether a route takes a query key, such as the dry run of the ask writes,
// before it sends one.
func TestTheV2IndexListsTheQueryKeysEachRouteReads(t *testing.T) {
	t.Parallel()
	entries := map[string]core.RouteIndexV2EntryForTest{}
	for _, entry := range requestkit.RouteIndexV2EntriesForTest(requestkit.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))))) {
		if entry.Query == nil || !slices.IsSorted(entry.Query) {
			t.Errorf("%s %s lists the query keys %v, want a sorted list", entry.Method, entry.Path, entry.Query)
		}
		entries[entry.Method+" "+entry.Path] = entry
	}
	for route, want := range map[string][]string{
		"POST /api/v2/issues/{key}/asks":     {"dry_run", "session"},
		"POST /api/v2/artifacts/{id}/asks":   {"dry_run", "session"},
		"PATCH /api/v2/asks/{id}":            {"dry_run", "session"},
		"POST /api/v2/issues/{key}/comments": {"session"},
		"POST /api/v2/me/capability-checks":  {},
	} {
		entry, served := entries[route]
		if !served || !slices.Equal(entry.Query, want) {
			t.Errorf("%s's index entry (served %v) lists the query keys %v, want %v", route, served, entry.Query, want)
		}
	}
	if asks := entries["GET /api/v2/asks"].Query; !slices.Contains(asks, "limit") || !slices.Contains(asks, "session") {
		t.Errorf("GET /api/v2/asks's index entry lists the query keys %v, want limit and session among them", asks)
	}
}
