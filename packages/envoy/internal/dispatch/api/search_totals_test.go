package api

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// decidedSearchCountCap is the most matches a search of the present counts, as the owner chose
// it. It is a number here rather than contracts.SearchTotalCap, so that a change of that constant
// fails the test that holds the choice.
const decidedSearchCountCap = 1000

// searchTotalsReading is what one answer of a search route counts: its total, its reachable and
// its total_capped.
type searchTotalsReading struct {
	total, reachable int
	capped           bool
}

// readSearchTotals reads target as alice, from GET /api/v1/search, GET /api/v1/search/results or
// GET /api/v2/search-results by its path, and answers what it counts, how many hits its page holds
// and its degraded mark.
func readSearchTotals(t *testing.T, handler http.Handler, target string) (searchTotalsReading, int, string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if strings.HasPrefix(target, "/api/v2/") {
		answer := decodeBody[searchResultsV2](t, response)
		return searchTotalsReading{answer.Total, answer.Reachable, answer.TotalCapped}, len(answer.Items), answer.Degraded
	}
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	return searchTotalsReading{answer.Total, answer.Reachable, answer.TotalCapped}, len(answer.Results), answer.Degraded
}

// seedSextantMessagesBySQL writes count messages by alice on issueKey in one statement, the nth
// saying "Sextant reading n.", as seedSearchMessages words them. It writes no graph node, since an
// item that no node names is visible to every reader (refs.VisibleNode): each message is a match
// that alice may read, and a thousand of them cost one statement rather than a node write each.
func seedSextantMessagesBySQL(t *testing.T, database *store.Store, issueKey string, count int) {
	t.Helper()
	written, err := database.Pool.Exec(context.Background(), `
		insert into messages (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}'::jsonb, 'Sextant reading ' || n || '.'
		  from generate_series(1, $2::int) n`, issueKey, count)
	if err != nil {
		t.Fatalf("write %d messages on %s: %v", count, issueKey, err)
	}
	if written.RowsAffected() != int64(count) {
		t.Fatalf("wrote %d messages on %s, want %d", written.RowsAffected(), issueKey, count)
	}
}

// A search of the present counts its matches up to the cap of 1,000 and says in total_capped that
// more match, on GET /api/v1/search, GET /api/v1/search/results and GET /api/v2/search-results,
// keyword-only and with its meaning arms. 1,001 messages hold "sextant": 1,000 in CAPA and one in
// CAPB. A search of every project, and /api/v2's search naming both projects, counts 1,000 with
// total_capped true; CAPA's 1,000 are the cap and no more, counted 1,000 with total_capped false;
// CAPB's one is counted as it is. Every hit is a message and the meaning list holds none, since no
// message has a window, so reachable is the message list's depth wherever more messages match.
// A count capped at 10,000, or not capped at all, answers 1,001 and total_capped false where 1,001
// match.
func TestSearchCountsItsMatchesUpToAThousandOnBothVersions(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"sextant": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	crowded := createInteractionIssue(t, handler, "CAPA", "Chart the harbour", "The harbour chart.")
	lone := createInteractionIssue(t, handler, "CAPB", "Chart the estuary", "The estuary chart.")
	seedSextantMessagesBySQL(t, database, crowded.Key, decidedSearchCountCap)
	seedSextantMessagesBySQL(t, database, lone.Key, 1)
	drainThenAnalyze(t, context.Background(), database, "analyze search_items")

	capped := searchTotalsReading{total: decidedSearchCountCap, reachable: contracts.SearchKindDepth, capped: true}
	rows := []struct {
		name   string
		query  url.Values
		v2Only bool
		want   searchTotalsReading
	}{
		{"every project, 1,001 matches", url.Values{"q": {"sextant"}}, false, capped},
		{"CAPA, 1,000 matches", url.Values{"q": {"sextant"}, "project": {"CAPA"}}, false,
			searchTotalsReading{total: decidedSearchCountCap, reachable: contracts.SearchKindDepth}},
		{"CAPB, 1 match", url.Values{"q": {"sextant"}, "project": {"CAPB"}}, false, searchTotalsReading{total: 1, reachable: 1}},
		{"CAPA and CAPB, 1,001 matches", url.Values{"q": {"sextant"}, "project": {"CAPA", "CAPB"}}, true, capped},
	}
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		for _, row := range rows {
			if row.v2Only && !strings.HasPrefix(path, "/api/v2/") {
				continue
			}
			for _, keywordsOnly := range []bool{true, false} {
				mode := "with meaning"
				query := maps.Clone(row.query)
				if keywordsOnly {
					mode = "keywords only"
					query.Set("keywords_only", "true")
				}
				target := path + "?" + query.Encode()
				t.Run(path+"/"+row.name+", "+mode, func(t *testing.T) {
					got, hits, degraded := readSearchTotals(t, handler, target)
					page := min(searchDefaultLimit, row.want.reachable)
					if got != row.want || hits != page || degraded != "" {
						t.Errorf("GET %s answered total %d, reachable %d and total_capped %t over %d hits, degraded %q; want %d, %d and %t over %d hits, not degraded",
							target, got.total, got.reachable, got.capped, hits, degraded, row.want.total, row.want.reachable, row.want.capped, page)
					}
				})
			}
		}
	}
}
