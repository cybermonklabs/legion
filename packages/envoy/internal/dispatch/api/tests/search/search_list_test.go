//go:build testhooks

package search_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	searchops "github.com/sjawhar/envoy/dispatchops/search"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

var searchListPath = searchorigin.V2Search.String()

func hitPageAt(t *testing.T, handler http.Handler, target, login string) searchops.HitPage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[searchops.HitPage](t, response)
}

func searchMembers(t *testing.T, handler http.Handler, target, login string) map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	var members map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil || response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s (%v)", target, login, response.Code, response.Body.String(), err)
	}
	for _, own := range []string{"took_ms", "search_id", "limit", "offset", "next"} {
		delete(members, own)
	}
	return members
}

func TestTheOneSearchAnswersWhatTheSearchesBeforeItAnswer(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	word := "q=" + url.QueryEscape(apitest.ProjectAccessWord)
	for _, query := range []string{
		word,
		word + "&keywords_only=true",
		word + "&limit=2",
		word + "&project=OPEN",
		word + "&project=OPEN&project=VAULT",
		word + "&kind=issue",
		word + "&kind=ask&kind=comment&keywords_only=true",
		word + "&status=triage",
		word + "&author=alice",
		word + "&from=2000-01-01T00:00:00Z",
		word + "&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z",
		word + "&from=2000-01-01T01:00:00%2B01:00&to=2100-01-01T01:00:00%2B01:00",
		"q=1&number_project=OPEN",
		"q=OPEN-1",
		"q=OPEN-1&kind=issue",
		"q=the+-ferryboat&keywords_only=true",
	} {
		t.Run(query, func(t *testing.T) {
			for _, login := range []string{"alice", "bob"} {
				before := searchMembers(t, f.Handler, searchorigin.V2SearchResults.String()+"?"+query, login)
				if got := searchMembers(t, f.Handler, searchListPath+"?"+query, login); !reflect.DeepEqual(got, before) {
					t.Errorf("as %s the search answers\n%v\nwhere /api/v2/search-results answers\n%v", login, got, before)
				}
				if hits, _ := before["items"].([]any); len(hits) == 0 {
					t.Errorf("as %s the search finds nothing, so the equal answers show nothing", login)
				}
			}
		})
	}

	t.Run("updated_since of /api/v1/search/results is from", func(t *testing.T) {
		since := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
		before := searchMembers(t, f.Handler, searchorigin.V1SearchResults.String()+"?"+word+"&updated_since="+since, "alice")
		got := searchMembers(t, f.Handler, searchListPath+"?"+word+"&from="+since, "alice")
		if !reflect.DeepEqual(got["items"], before["results"]) || got["total"] != before["total"] || got["total"] == float64(0) {
			t.Errorf("from answers %v of %v\nwhere updated_since answers %v of %v", got["items"], got["total"], before["results"], before["total"])
		}
	})
}

func TestTheNextOfASearchLeadsThroughEachHit(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "LEADS", "Lanternwick")
	const query = "?keywords_only=true&kind=issue&q=lanternwick"
	whole := hitPageAt(t, handler, searchListPath+query+"&limit=50", "alice")
	if len(whole.Items) != 6 || whole.Next != nil || whole.Offset != 0 {
		t.Fatalf("one page of 50 answers %d hits, offset %d and next %v; want the six issues and no next page", len(whole.Items), whole.Offset, whole.Next)
	}

	target, found := searchListPath+query+"&limit=4", 0
	var second string
	for _, want := range []struct {
		hits, offset int
		last         bool
	}{{hits: 4}, {hits: 2, offset: 4, last: true}} {
		page := hitPageAt(t, handler, target, "alice")
		if len(page.Items) != want.hits || page.Offset != want.offset || page.Total != 6 || page.Reachable != 6 || (page.Next == nil) != want.last {
			t.Fatalf("GET %s answers %d hits, offset %d, total %d, reachable %d, next %v; want %+v of six",
				target, len(page.Items), page.Offset, page.Total, page.Reachable, page.Next, want)
		}
		for _, hit := range page.Items {
			if hit.ID != whole.Items[found].ID {
				t.Errorf("hit %d of the pages is %s, and of the one page %s", found+1, hit.ID, whole.Items[found].ID)
			}
			found++
		}
		if page.Next != nil {
			target, second = *page.Next, *page.Next
		}
	}

	t.Run("a page of another size begins at the same hit", func(t *testing.T) {
		page := hitPageAt(t, handler, strings.Replace(second, "limit=4", "limit=1", 1), "alice")
		if len(page.Items) != 1 || page.Offset != 4 || page.Items[0].ID != whole.Items[4].ID {
			t.Errorf("the token with limit=1 answers %v at offset %d, want %s at 4", page.Items, page.Offset, whole.Items[4].ID)
		}
	})

	t.Run("a page behind the last hit is empty", func(t *testing.T) {
		for _, before := range []int64{6, 1 << 40} {
			page := hitPageAt(t, handler, searchListPath+query+"&page_token="+hitToken(t, query, before), "alice")
			if len(page.Items) != 0 || page.Next != nil || page.Offset != int(before) {
				t.Errorf("behind %d hits the search answers %d hits, offset %d and next %v; want an empty last page", before, len(page.Items), page.Offset, page.Next)
			}
		}
	})

	for name, refused := range map[string]struct {
		target string
		code   apicode.Code
	}{
		"no token of this list":                     {searchListPath + query + "&page_token=nonsense", apicode.PageTokenInvalid},
		"a token with fewer than no hits before it": {searchListPath + query + "&page_token=" + hitToken(t, query, -4), apicode.PageTokenInvalid},
		"a token of other words":                    {strings.Replace(second, "lanternwick", "pelican", 1), apicode.PageTokenFilters},
		"a token of another filter":                 {second + "&project=LEADS", apicode.PageTokenFilters},
		"offset":                                    {searchListPath + query + "&offset=4", apicode.QueryKeyUnknown},
	} {
		t.Run(name, func(t *testing.T) { requireSearchRefused(t, handler, refused.target, refused.code, "") })
	}
}

// hitToken is a token of the search, made in the order of its pages for a count that no page gives.
func hitToken(t *testing.T, query string, before int64) string {
	t.Helper()
	sent, err := url.ParseQuery(strings.TrimPrefix(query, "?"))
	if err != nil {
		t.Fatalf("read the query: %v", err)
	}
	page, err := keyset.Open(apisearch.HitOrderForTest, searchListPath, sent, 1)
	if err != nil {
		t.Fatalf("open the first page: %v", err)
	}
	_, next := keyset.Cut(page, []int64{before, before + 1}, func(place int64) keyset.Place { return keyset.Place{keyset.IntegerValue(place)} })
	address, err := url.Parse(*next)
	if err != nil {
		t.Fatalf("read next: %v", err)
	}
	return url.QueryEscape(address.Query().Get("page_token"))
}

func requireSearchRefused(t *testing.T, handler http.Handler, target string, code apicode.Code, named string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	got, message := testserver.RefusalOf(t, response)
	if response.Code != code.Status() || got != code.Name() || !strings.Contains(message, named) {
		t.Errorf("GET %.200s answers %d %s, want %d %s that names %q", target, response.Code, response.Body.String(), code.Status(), code.Name(), named)
	}
}

func TestAnOpenedHitOfALaterPageIsTakenAtItsPlaceInTheWholeSearch(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "PLACED", "Lanternwick")
	first := hitPageAt(t, handler, searchListPath+"?q=lanternwick&kind=issue&limit=4", "alice")
	if first.Next == nil {
		t.Fatalf("the first page of four names no next page: %+v", first)
	}
	later := hitPageAt(t, handler, *first.Next, "alice")
	api.ServerDetachedForTest(served).Wait()

	hit := later.Items[1]
	requireOpenedHitRefused(t, "a hit at its place on the page alone",
		openHit(t, handler, later.SearchID, "alice", uuid.NewString(), openedHitOf(hit, 2)), apicode.OpenedHitNotAtRank)
	if opened := openHit(t, handler, later.SearchID, "alice", uuid.NewString(), openedHitOf(hit, later.Offset+2)); opened.Code != http.StatusCreated {
		t.Fatalf("the second hit of the page behind four is refused at 6: %d %s", opened.Code, opened.Body.String())
	}
	requireOpenedHits(t, database, "the hit at offset plus its place", later.SearchID, storedOpenedHit{Rank: 6, Kind: hit.Kind, ItemID: hit.ID})
}

func TestTheRecordOfASearchNamesTheAddressThatAnsweredIt(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "PLACED", "Lanternwick")
	page := hitPageAt(t, handler, searchListPath+"?q=lanternwick", "alice")
	api.ServerDetachedForTest(served).Wait()

	records := testserver.SearchRecordsWhere(t, database, "id = $1::uuid", page.SearchID)
	if len(records) != 1 {
		t.Fatalf("the search %s has %d records, want one", page.SearchID, len(records))
	}
	if records[0].Source != searchListPath {
		t.Errorf("the record's source is %q, want %q", records[0].Source, searchListPath)
	}
}

func TestTheSearchGivesDisplayTreesToTheCallerWhoAsksForThem(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	query := "?keywords_only=true&q=" + url.QueryEscape(apitest.ProjectAccessWord)
	for _, asked := range []bool{false, true} {
		hits := func(path string) []displaymodel.SearchResult {
			return apitest.DecodeBody[searchops.HitPage](t, apitest.TreesRequest(t, f.Handler, path+query, asked)).Items
		}
		got, before := hits(searchListPath), hits(searchorigin.V2SearchResults.String())
		if len(got) == 0 || !reflect.DeepEqual(got, before) {
			t.Errorf("with display trees asked for: %t, the search answers\n%+v\nwhere /api/v2/search-results answers\n%+v", asked, got, before)
		}
		if given := slices.ContainsFunc(got, func(hit displaymodel.SearchResult) bool { return hit.SnippetTree != nil }); given != asked {
			t.Errorf("with display trees asked for: %t, a hit carries a snippet_tree: %t", asked, given)
		}
	}
}

func TestTheSearchRefusesWhatItDoesNotTake(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for query, refused := range map[string]struct {
		code  apicode.Code
		named string
	}{
		"":             {apicode.InvalidInput, "q"},
		"q=":           {apicode.InvalidInput, "q"},
		"q=+":          {apicode.InvalidInput, "q"},
		"q=x":          {apicode.InvalidInput, "q"},
		"q=lamp&q=oil": {apicode.InvalidInput, "q"},
		"q=" + strings.Repeat("a", contracts.SearchQueryMax+1): {apicode.CapExceeded, "q"},
		"q=lamp&project=":              {apicode.InvalidInput, "project"},
		"q=lamp&project=no-key":        {apicode.InvalidInput, "project"},
		"q=lamp&number_project=no-key": {apicode.InvalidInput, "number_project"},
		"q=lamp&kind=":                 {apicode.InvalidInput, "kind"},
		"q=lamp&kind=note":             {apicode.InvalidInput, "kind"},
		"q=lamp&kind=message":          {apicode.InvalidInput, `"issue, document, comment, ask"`},
		"q=lamp&kind=issue,document":   {apicode.InvalidInput, "kind"},
		"q=lamp&status=asleep":         {apicode.InvalidInput, "status"},
		"q=lamp&author=":               {apicode.InvalidInput, "author"},
		"q=lamp&author=" + strings.Repeat("a", apisearch.SearchAuthorMaxForTest+1): {apicode.InvalidInput, "author"},
		"q=lamp&from=yesterday": {apicode.InvalidInput, "from"},
		"q=lamp&to=":            {apicode.InvalidInput, "to"},
		"q=lamp&from=2026-02-01T00:00:00Z&to=2026-01-01T00:00:00Z": {apicode.InvalidInput, "from"},
		"q=lamp&from=2026-01-01T00:00:00Z&to=2026-01-01T00:00:00Z": {apicode.InvalidInput, "from"},
		"q=lamp&keywords_only=yes":                                 {apicode.InvalidInput, "keywords_only"},
		"q=lamp&limit=0":                                           {apicode.InvalidInput, "limit"},
		"q=lamp&limit=51":                                          {apicode.InvalidInput, "limit"},
		"q=lamp&limit=few":                                         {apicode.InvalidInput, "limit"},
		"q=lamp&updated_since=2026-01-01T00:00:00Z":                {apicode.QueryKeyUnknown, "updated_since"},
	} {
		t.Run(query[:min(len(query), 60)], func(t *testing.T) {
			requireSearchRefused(t, handler, searchListPath+"?"+query, refused.code, refused.named)
		})
	}
}

func TestTheSearchAtACutAnswersWhatItAnsweredThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "THEN", "Count the shorebirds", "The count's notes.")
	before := w.Comment(t, "The zebrafinch survey, before the cut.")
	cut := w.Cut(t)
	w.Comment(t, "The zebrafinch survey, after the cut.")
	w.Fill(t, cut)
	if now := hitPageAt(t, w.handler, searchListPath+"?q=zebrafinch&keywords_only=true", "alice"); now.Total != 2 {
		t.Fatalf("the search now finds %d comments, want both", now.Total)
	}

	for _, query := range []string{"q=zebrafinch", "q=zebrafinch&keywords_only=true", "q=zebrafinch&project=THEN&kind=comment"} {
		target := testserver.WithAsOf(t, searchListPath+"?"+query, cut)
		response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
			t.Fatalf("GET %s: status=%d %s=%q body=%s", target, response.Code, contracts.DispatchAsOfHeader,
				response.Header().Get(contracts.DispatchAsOfHeader), response.Body.String())
		}
		page := apitest.DecodeBody[searchops.HitPage](t, response)
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != before {
			t.Errorf("GET %s answers %+v of %d, want the one comment of then", target, page.Items, page.Total)
		}
		old := searchMembers(t, w.handler, testserver.WithAsOf(t, searchorigin.V1SearchResults.String()+"?"+query, cut), "alice")
		if got := searchMembers(t, w.handler, target, "alice"); !reflect.DeepEqual(got["items"], old["results"]) || got["reachable"] != old["reachable"] {
			t.Errorf("GET %s answers\n%v\nwhere /api/v1/search/results answers\n%v", target, got["items"], old["results"])
		}
	}

	for query, named := range map[string]string{
		"q=zebrafinch&to=2100-01-01T00:00:00Z":    "to",
		"q=zebrafinch&project=THEN&project=OTHER": "second project",
	} {
		requireSearchRefused(t, w.handler, testserver.WithAsOf(t, searchListPath+"?"+query, cut), apicode.AsOfNotServed, named)
	}
}
