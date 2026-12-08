package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The count's corpus (newSearchCountWorld): searchCountMatches messages hold searchCountWord,
// more than contracts.SearchCountCap, and searchCountFew others hold searchCountFewWord, fewer.
const (
	searchCountWord    = "pangolin"
	searchCountMatches = 12_000
	searchCountFewWord = "armadillo"
	searchCountFew     = 50
)

// searchCountWorld is a server with no embedder, so each full search runs the keyword statement
// alone, holding the count's corpus on one issue, and the cut taken once the corpus was written,
// which the keyword table a search at a past time reads is filled past.
type searchCountWorld struct {
	handler http.Handler
	cut     asof.Cut
}

// newSearchCountWorld writes the count's corpus on one issue as SQL, in one statement, so twelve
// thousand messages take seconds and not a request each. Each message is written as its route
// writes it, its search column filled by the messages' own trigger, with the message.created event
// that route appends beside it (writeSearchResultsEvents says how such an event is written): of
// the issue, at its next seq, at the message's own created_at, notified and recorded published, so
// no server of the test sends twelve thousand events anywhere. The issue is advanced to its newest
// event, the corpus is taken into the search table a search of the present reads through the
// queue rows its inserts left (drainSearchItems), the cut is taken once the server's detached
// work is done, and the keyword table a search at a past time reads is filled past it.
func newSearchCountWorld(t *testing.T) searchCountWorld {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CNT", "Burrow survey", "The survey counts burrows.")
	ctx := t.Context()
	written, err := database.Pool.Exec(ctx, `
		with written as (
		  insert into messages (issue_key, author, body)
		  select $1, '{"kind":"user","id":"alice"}',
		         case when n <= $2::int then 'A ' || $4::text else 'An ' || $5::text end || ' sighting, ' || n || '.'
		  from generate_series(1, $2::int + $3::int) n
		  returning id, issue_key, author, body, target, created_at
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
		select w.issue_key, i.last_seq + row_number() over (order by w.id), 'message.created', w.author,
		       jsonb_build_object('id', w.id, 'issue_key', w.issue_key, 'author', w.author, 'body', w.body,
		                          'target', w.target, 'created_at', w.created_at),
		       true, w.created_at, w.created_at
		  from written w join issues i on i.key = w.issue_key
	`, issue.Key, searchCountMatches, searchCountFew, searchCountWord, searchCountFewWord)
	if err != nil {
		t.Fatalf("write the count's corpus: %v", err)
	}
	if written.RowsAffected() != searchCountMatches+searchCountFew {
		t.Fatalf("writing the count's corpus wrote %d events, want %d", written.RowsAffected(), searchCountMatches+searchCountFew)
	}
	if _, err := database.Pool.Exec(ctx, `
		update issues i set last_seq = e.seq, last_event_at = e.created_at, last_event_at_seq = e.seq
		  from (select seq, created_at from events where issue_key = $1 order by seq desc limit 1) e
		 where i.key = $1
	`, issue.Key); err != nil {
		t.Fatalf("advance the issue to its newest event: %v", err)
	}
	drainSearchItems(t, database)
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze the count's corpus: %v", err)
	}
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	return searchCountWorld{handler: handler, cut: cut}
}

// searchMembers is one answer as the wire carries it: its status and each member's JSON, so a test
// reads a null apart from a number, and a member left out apart from either.
func searchMembers(t *testing.T, handler http.Handler, target string) (int, map[string]json.RawMessage) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	var members map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
		t.Fatalf("GET %s answered %d %s, which is no JSON object: %v", target, response.Code, response.Body.String(), err)
	}
	return response.Code, members
}

// searchCountMembers is what an answer counts, as the JSON of its total, reachable and
// total_capped members.
type searchCountMembers struct{ total, reachable, capped string }

// countMembersOf reads members' count, and how many hits the page under key holds.
func countMembersOf(t *testing.T, members map[string]json.RawMessage, key string) (searchCountMembers, int) {
	t.Helper()
	var hits []json.RawMessage
	if err := json.Unmarshal(members[key], &hits); err != nil {
		t.Fatalf("the answer's %s is %s, no list of hits: %v", key, members[key], err)
	}
	return searchCountMembers{string(members["total"]), string(members["reachable"]), string(members["total_capped"])}, len(hits)
}

// TestSearchCountsItsMatchesUpToTenThousand checks that a search's
// answer counts its matches up to contracts.SearchCountCap and says in total_capped that more
// match, and a request that asks for no count (count=none) is answered total and reachable null.
// On GET /api/v1/search/results and GET /api/v2/search-results alike:
//
//  1. A search that sends no count, of a word searchCountMatches messages hold, is answered
//     total 10000 and total_capped true; reachable is what the pages can return, as before the
//     cap: one kind matches, which lists its best contracts.SearchKindDepth. count=capped answers
//     the same.
//  2. A search of a word searchCountFew messages hold is answered total and reachable 50, and
//     total_capped false.
//  3. count=none is answered total and reachable null and total_capped false, with the page of
//     hits all the same.
//  4. Any other count, a blank one and the parameter repeated are 400, under /api/v1's code of its
//     own and the /api/v2 decoder's refusal of a value its enum does not hold.
//
// And at a cut (7), where the search runs the statements it ran before the cap: a search that
// sends no count is answered its exact count, past the cap, with total_capped false, and
// count=none is answered null.
//
// The corpus is written as SQL (newSearchCountWorld), and the test logs how long it took.
func TestSearchCountsItsMatchesUpToTenThousand(t *testing.T) {
	t.Parallel()
	started := time.Now()
	world := newSearchCountWorld(t)
	t.Logf("the corpus, its events and the keyword table's fill past the cut: %v", time.Since(started).Round(time.Millisecond))

	depth := strconv.Itoa(contracts.SearchKindDepth)
	capped := searchCountMembers{strconv.Itoa(contracts.SearchCountCap), depth, "true"}
	for _, route := range []struct {
		path, hits string
		refusal    string
	}{
		{"/api/v1/search/results", "results", apicode.InvalidCount.V1Name()},
		{"/api/v2/search-results", "items", apicode.InvalidQuery.Name()},
	} {
		for _, row := range []struct {
			name  string
			query url.Values
			want  searchCountMembers
		}{
			{"1. more matches than the cap, no count", url.Values{"q": {searchCountWord}}, capped},
			{"1. more matches than the cap, count=capped", url.Values{"q": {searchCountWord}, "count": {"capped"}}, capped},
			{"2. fewer matches than the cap", url.Values{"q": {searchCountFewWord}},
				searchCountMembers{strconv.Itoa(searchCountFew), strconv.Itoa(searchCountFew), "false"}},
			{"3. count=none", url.Values{"q": {searchCountWord}, "count": {"none"}}, searchCountMembers{"null", "null", "false"}},
		} {
			t.Run(route.path+"/"+row.name, func(t *testing.T) {
				target := route.path + "?" + row.query.Encode()
				status, members := searchMembers(t, world.handler, target)
				got, hits := countMembersOf(t, members, route.hits)
				if status != http.StatusOK || got != row.want || hits == 0 {
					t.Errorf("GET %s answered %d with total %s, reachable %s and total_capped %s over %d hits; want 200 with %s, %s and %s over a page of hits",
						target, status, got.total, got.reachable, got.capped, hits, row.want.total, row.want.reachable, row.want.capped)
				}
			})
		}
		for name, values := range map[string][]string{
			"another value": {"every"}, "a blank value": {""}, "the parameter repeated": {"capped", "none"},
		} {
			t.Run(route.path+"/4. "+name, func(t *testing.T) {
				target := route.path + "?" + url.Values{"q": {searchCountWord}, "count": values}.Encode()
				status, members := searchMembers(t, world.handler, target)
				if code := string(members["code"]); status != http.StatusBadRequest || code != strconv.Quote(route.refusal) {
					t.Errorf("GET %s answered %d %s, want 400 %s", target, status, code, route.refusal)
				}
			})
		}
	}

	for _, row := range []struct {
		name  string
		query url.Values
		want  searchCountMembers
	}{
		{"7. at a cut, no count", url.Values{"q": {searchCountWord}}, searchCountMembers{strconv.Itoa(searchCountMatches), depth, "false"}},
		{"7. at a cut, count=none", url.Values{"q": {searchCountWord}, "count": {"none"}}, searchCountMembers{"null", "null", "false"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := withAsOf(t, "/api/v1/search/results?"+row.query.Encode(), world.cut)
			status, members := searchMembers(t, world.handler, target)
			got, hits := countMembersOf(t, members, "results")
			if status != http.StatusOK || got != row.want || hits == 0 {
				t.Errorf("GET %s answered %d with total %s, reachable %s and total_capped %s over %d hits; want 200 with %s, %s and %s over a page of hits",
					target, status, got.total, got.reachable, got.capped, hits, row.want.total, row.want.reachable, row.want.capped)
			}
		})
	}
}

// mainSearchResponse is model.SearchResponse as main declares it, before the count's cap: the
// answer a client built from main's contract decodes, its total and reachable numbers and no
// total_capped.
type mainSearchResponse struct {
	Results   []model.SearchResult     `json:"results"`
	Total     int                      `json:"total"`
	Reachable int                      `json:"reachable"`
	Limit     int                      `json:"limit"`
	Offset    int                      `json:"offset"`
	TookMS    int64                    `json:"took_ms"`
	Degraded  string                   `json:"degraded,omitempty"`
	Query     model.SearchQueryReading `json:"query"`
	Filters   model.SearchFilters      `json:"filters"`
}

// mainSearchResultsV2 is GET /api/v2/search-results's answer as main declares it: the page of
// main's envelope, its total a number, and reachable a number beside it.
type mainSearchResultsV2 struct {
	Items     []model.SearchResult     `json:"items"`
	Total     int                      `json:"total"`
	Limit     int                      `json:"limit"`
	Offset    int                      `json:"offset"`
	Reachable int                      `json:"reachable"`
	TookMS    int64                    `json:"took_ms"`
	Degraded  string                   `json:"degraded,omitempty"`
	Query     model.SearchQueryReading `json:"query"`
	Filters   searchFiltersV2          `json:"filters"`
}

// TestSearchAnswersAnOldClientReads holds the rule of AGENTS.md that a contract changes so the
// clients already deployed can still read it: a full search
// that sends no count, from GET /api/v1/search, GET /api/v1/search/results and GET
// /api/v2/search-results, decodes into main's own declaration of the answer (mainSearchResponse,
// mainSearchResultsV2) with no error, and the client reads total and reachable as the numbers the
// search counted and broadened false. Go decodes a null into an int as no value at all, so each
// member is also read off the wire: a number, and broadened present and false. A client built
// before the cap knows no total_capped, which every one of them leaves aside.
func TestSearchAnswersAnOldClientReads(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedSearchCorpus(t, handler)
	drainSearchItems(t, database)
	query := url.Values{"q": {"astrolabe"}}.Encode()
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		t.Run(path, func(t *testing.T) {
			response := searchRequestOn(t, handler, path, query)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s?%s: status=%d body=%s", path, query, response.Code, response.Body.String())
			}
			var total, reachable, hits int
			var broadened bool
			var err error
			if path == "/api/v2/search-results" {
				var old mainSearchResultsV2
				err = json.Unmarshal(response.Body.Bytes(), &old)
				total, reachable, hits, broadened = old.Total, old.Reachable, len(old.Items), old.Query.Broadened
			} else {
				var old mainSearchResponse
				err = json.Unmarshal(response.Body.Bytes(), &old)
				total, reachable, hits, broadened = old.Total, old.Reachable, len(old.Results), old.Query.Broadened
			}
			if err != nil {
				t.Fatalf("GET %s?%s does not decode into main's answer: %v\n%s", path, query, err, response.Body.String())
			}
			var members struct {
				Total     json.RawMessage            `json:"total"`
				Reachable json.RawMessage            `json:"reachable"`
				Query     map[string]json.RawMessage `json:"query"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
				t.Fatalf("GET %s?%s: decode the answer's members: %v", path, query, err)
			}
			wireTotal, totalErr := strconv.Atoi(string(members.Total))
			wireReachable, reachableErr := strconv.Atoi(string(members.Reachable))
			if totalErr != nil || reachableErr != nil || total != wireTotal || reachable != wireReachable || total == 0 || hits == 0 {
				t.Errorf("GET %s?%s: main's client reads total %d and reachable %d over %d hits, where the wire holds %s and %s; want the same numbers, and a match",
					path, query, total, reachable, hits, members.Total, members.Reachable)
			}
			if broadened || string(members.Query["broadened"]) != "false" {
				t.Errorf("GET %s?%s: main's client reads broadened %t, where the wire holds %q; want false, which a full search of a word the corpus holds answers",
					path, query, broadened, members.Query["broadened"])
			}
		})
	}
}

// TestAKeystrokeSearchThatAsksForNoCountStillBroadens checks that the bar's
// keystroke request (keywords_only=true) asks for no count (count=none), and a query of two words
// that no item holds together but each of which an item holds is still searched a second time
// over its rarest words, and answered broadened with both items. runSearch decides it on the
// statement's own count, before the count the request asked for is applied
// (searchParameters.countAnswer), so a decision read off the answer's null total would fail here.
func TestAKeystrokeSearchThatAsksForNoCountStillBroadens(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "BRCN", "Harbour pilot roster", "")
	walrus := searchComment(t, handler, issue.Key, "alice", "A walrus hauled out on the slipway.")
	narwhal := searchComment(t, handler, issue.Key, "alice", "A narwhal surfaced past the breakwater.")
	drainSearchItems(t, database)

	query := url.Values{"q": {"walrus narwhal"}, "keywords_only": {"true"}, "count": {"none"}}.Encode()
	for _, path := range []string{"/api/v1/search/results", "/api/v2/search-results"} {
		t.Run(path, func(t *testing.T) {
			response := searchRequestOn(t, handler, path, query)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s?%s: status=%d body=%s", path, query, response.Code, response.Body.String())
			}
			var answer model.SearchResponse
			if path == "/api/v2/search-results" {
				v2 := decodeBody[searchResultsV2](t, response)
				answer = model.SearchResponse{Results: v2.Items, Total: v2.Total, Reachable: v2.Reachable, Query: v2.Query}
			} else {
				answer = decodeBody[model.SearchResponse](t, response)
			}
			rows := searchRowsOf(answer)
			if !answer.Query.Broadened || !slices.Contains(rows, "comment "+walrus) || !slices.Contains(rows, "comment "+narwhal) {
				t.Errorf("GET %s?%s answered %v, broadened %t; want both comments, broadened", path, query, rows, answer.Query.Broadened)
			}
			if answer.Total != nil || answer.Reachable != nil {
				t.Errorf("GET %s?%s answered total %d and reachable %d, want both null: the request asked for no count",
					path, query, counted(answer.Total), counted(answer.Reachable))
			}
		})
	}
}
