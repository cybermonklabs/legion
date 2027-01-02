//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	searchRowKeysWord   = "zqrowkeys"
	searchRowKeysNumber = "4242424242"
	searchkitPlace      = "internal/dispatch/api/search/searchkit."
)

const searchAskPastWording = "the past wording of an ask (asof.AsksWordingUnknownSQL) computes the ask's key inside the comparison"

var searchRowKeysLeftOut = map[[2]string]string{
	{"readBM25As", "artifacts"}:         "#22579 sends readBM25As as the tables' owner",
	{"querySearchPage", "asks"}:         searchAskPastWording,
	{"(*Server).RelatedSearch", "asks"}: searchAskPastWording,
	{"(*Server).readIssueKey", "asks"}:  searchAskPastWording,
}

func searchRowKeysServe(t *testing.T, handler http.Handler, ctx context.Context, request *http.Request) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(ctx))
	if response.Code != http.StatusOK {
		t.Fatalf("alice sends %s %s: %d %s", request.Method, request.URL, response.Code, response.Body.String())
	}
}

type searchRowKeysSent struct{ what, marker string }

func searchRowKeysSearch(q url.Values) *http.Request {
	return apitest.SearchAs("/api/v1/search/results?"+q.Encode(), "alice", "")
}

// TestASearchByMeaningKeepsItsIndexesUnderTheRequestRole: on the request pool, alice searches by words and by meaning.
// The page goes as dispatch_app, and on PostgreSQL 18.7 and later none of the statements that searchkit sends searches
// artifacts, asks, comments or issues without an index that the tables' owner uses, but for the senders and tables of
// searchRowKeysLeftOut, whose faults the test logs with the reason. The test logs every fault. The statements are the
// ones that the route sends, whatever their text. An older server keeps the indexes of leaky conditions too, so the test
// logs that the index check is not applicable there.
func TestASearchByMeaningKeepsItsIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	searchRowKeysHold(t, func(*testing.T, string) []*http.Request {
		return []*http.Request{searchRowKeysSearch(url.Values{"q": {searchRowKeysWord}})}
	}, searchRowKeysSent{"the page of a search by meaning", "meaning_ask_candidates"})
}

// TestASearchByWordsAloneKeepsItsIndexesUnderTheRequestRole holds, as TestASearchByMeaningKeepsItsIndexesUnderTheRequestRole
// does, the page of a search by words alone.
func TestASearchByWordsAloneKeepsItsIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	searchRowKeysHold(t, func(*testing.T, string) []*http.Request {
		return []*http.Request{searchRowKeysSearch(url.Values{"q": {searchRowKeysWord}, "keywords_only": {"true"}})}
	})
}

// TestASearchByANumberKeepsItsIndexesUnderTheRequestRole holds, as TestASearchByMeaningKeepsItsIndexesUnderTheRequestRole
// does, a search by a number, whose exact-number reads go as dispatch_app.
func TestASearchByANumberKeepsItsIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	searchRowKeysHold(t, func(*testing.T, string) []*http.Request {
		return []*http.Request{searchRowKeysSearch(url.Values{"q": {searchRowKeysNumber}})}
	}, searchRowKeysSent{"the page of a search by a number", "literal_items as materialized"})
}

// TestASearchByAKeyKeepsItsIndexesUnderTheRequestRole holds, as TestASearchByMeaningKeepsItsIndexesUnderTheRequestRole
// does, a search by the key of an issue alone, whose key read goes as dispatch_app.
func TestASearchByAKeyKeepsItsIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	searchRowKeysHold(t, func(_ *testing.T, issue string) []*http.Request {
		return []*http.Request{searchRowKeysSearch(url.Values{"q": {issue}, "kind": {"issue"}})}
	}, searchRowKeysSent{"the key read", "where p.key = any($1::text[])"})
}

// TestARelatedCheckKeepsItsIndexesUnderTheRequestRole holds, as TestASearchByMeaningKeepsItsIndexesUnderTheRequestRole
// does, the check for the items related to a title of alice's project, which goes as dispatch_app.
func TestARelatedCheckKeepsItsIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	searchRowKeysHold(t, func(t *testing.T, _ string) []*http.Request {
		return []*http.Request{apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/projects/SEEN/related-searches",
			map[string]any{"title": "The " + searchRowKeysWord + " plan"}, "", ""), "alice")}
	}, searchRowKeysSent{"the related check", "m(kind, id, written_at, r)"})
}

func searchRowKeysHold(t *testing.T, send func(t *testing.T, issue string) []*http.Request, sent ...searchRowKeysSent) {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchRowKeysWord: apitest.QueryVector()}}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, SearchItemsWorkerRuns: true})
	testserver.SeedMember(t, database, deps, "alice", "full", "")
	issue := apitest.CreateInteractionIssue(t, handler, "SEEN", "The "+searchRowKeysWord+" plan", "").Key
	apitest.DecodeBody[model.Comment](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The " + searchRowKeysWord + " run " + searchRowKeysNumber + " holds"}, "alice"))
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Does the " + searchRowKeysWord + " plan hold?", "options": []map[string]any{{"label": "Keep"}, {"label": "Drop"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on %s: %d %s", issue, asked.Code, asked.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)

	roles := &atomic.Pointer[storetest.RequestRoles]{}
	roles.Store(&storetest.RequestRoles{})
	requests := testserver.WatchedRoutesOnRequests(t, database, served, roles,
		"GET /api/v1/search/results", "POST /api/v2/projects/{key}/related-searches")
	judged, statements := storetest.WithOwnRequestStatements(t.Context())
	for _, request := range send(t, issue) {
		searchRowKeysServe(t, requests, judged, request)
	}
	roles.Swap(&storetest.RequestRoles{}).Require(t, "the search's requests", store.RequestRole)

	texts := statements.Texts()
	for _, each := range sent {
		if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, each.marker) }) {
			t.Errorf("no statement of %s went as %s: %d statements", each.what, store.RequestRole, len(texts))
		}
	}
	server, loses := storetest.ServerLosesLeakyIndexConditions(t, database.Pool)
	if !loses {
		t.Logf("the index check of the search's statements is not applicable here: PostgreSQL %s keeps the index conditions that leaky forms lose on PostgreSQL 18.7 and later", server)
		return
	}
	watched := []string{"artifacts", "asks", "comments", "issues"}
	for _, fault := range statements.LostIndexes(t) {
		t.Logf("index fault: %s", fault)
		sender, inSearchkit := strings.CutPrefix(fault.Place, searchkitPlace)
		if !inSearchkit || !slices.Contains(watched, fault.Table) || fault.Check || fault.Refused != nil || fault.Closed {
			continue
		}
		sender, _, _ = strings.Cut(sender, " ")
		if reason, left := searchRowKeysLeftOut[[2]string{sender, fault.Table}]; left {
			t.Logf("left out: %s loses an index of %s: %s", sender, fault.Table, reason)
			continue
		}
		t.Errorf("a statement of the search as %s loses an index of %s (PostgreSQL %s): %s", store.RequestRole, fault.Table, server, fault)
	}
}
