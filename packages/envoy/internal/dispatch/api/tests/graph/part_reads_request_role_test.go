//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// editionsToSearch gives text_editions rows to search: the check of indexes cannot make up one that holds the conditions of
// that table.
const editionsToSearch = `
	insert into projects (key, name, default_assignee) values ('EDS', 'Editions', 'alice');
	insert into issues (key, project_key, number, title, created_by, rank) values ('EDS-1', 'EDS', 1, 'Editions', '{"kind":"user","id":"alice"}', 'U');
	with said as (insert into comments (issue_key, author, body) select 'EDS-1', '{"kind":"user","id":"alice"}', 'Word ' || n || '.' from generate_series(1, 500) n returning id, body)
	insert into text_editions (comment_id, place, number, at, words_in, part_ids, part_types, part_made, part_changed, part_from, part_to, text_sha256, next_part)
		select id, 1, 1, now(), 'item', '{b1}', '{p}', '{1}', '{1}', '{0}', array[length(body)], text_edition_sum(body), 2 from said;
	with asked as (insert into asks (issue_key, author, question) select 'EDS-1', '{"kind":"user","id":"alice"}', 'Word ' || n || '?' from generate_series(1, 500) n returning id, question, options, answer)
	insert into text_editions (ask_id, place, number, at, words_in, part_ids, part_types, part_made, part_changed, text_sha256, next_part)
		select id, 1, 1, now(), 'item', '{b1}', '{question}', '{1}', '{1}', text_edition_sum(array_to_string(
			text_edition_ask_sums(text_edition_ask_words(question, options, answer), '{question}', null), E'\n', 'a part without words')), 2 from asked`

// TestTheReadsOfPartsKeepTheirIndexesUnderRowPolicies asks each route that reads a part of a comment or of a question, the
// search among them, as the tables' owner and as the role of requests, which the row policies hold. Both get the same answer,
// and no statement of the second reads text_editions whole, or without a column, that the owner's plan searches by.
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
		want := answer(t.Context(), handler, route)
		if got := answer(judged, requests, route); !reflect.DeepEqual(got, want) {
			t.Errorf("%s, as the role of requests: %v, want the owner's answer, %v", route.read, got, want)
		}
	}
	for _, fault := range sent.LostIndexes(t, editionsToSearch) {
		if fault.Table == "text_editions" {
			t.Error(fault)
		}
	}
}
