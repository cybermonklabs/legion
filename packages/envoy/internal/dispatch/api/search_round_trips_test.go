package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// searchPlainRoundTrips is what a plain search of the present sends to Postgres once the server
// has read search_items ready (prepareSearchOfThePresent reads that once a process): the
// viewer's projects, the query's reading with its numnode (searchEngine.nodes), the transaction's
// begin, its settings with the bm25 read's plan settings (searchScanBeforeBM25Read), the bm25
// read, the reset of the plan settings with the bound the read left (readBM25InScan), the page
// statement, the rollback, the marks of the page's posts, their authors and the search's record.
const searchPlainRoundTrips = 11

// A plain search of the present, by keywords on a server with no embedder as the load test's
// Dispatch runs it and by meaning on one with an embedder, costs searchPlainRoundTrips round trips,
// counted on the search's own request (roundTrips) after a first search has read the server's
// one-time readiness. It sends no savepoint, which a request transaction may refuse, and no
// numnode statement of its own, since the query's reading answers it.
//
// Control: with runSearch's numnode statement sent again for a search the route read (the
// statement the reading replaced), each search made 12 round trips and this test failed.
func TestAPlainSearchOfThePresentCostsElevenRoundTrips(t *testing.T) {
	t.Parallel()
	const target = "/api/v1/search?q=outbox+latency"
	for _, c := range []struct {
		name     string
		embedder *fakeEmbedder
		degraded string
	}{
		{"keywords, no embedder", nil, contracts.SearchDegradedEmbedderUnavailable},
		{"meaning", &fakeEmbedder{vectors: map[string][]float32{"outbox latency": queryVector()}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			counter := &roundTrips{}
			options, database := tracedIssueReadOptions(t, counter)
			options.searchItemsWorkerRuns = true
			if c.embedder != nil {
				options.embedder = c.embedder
			}
			handler, _, _ := newTestServer(t, options)
			issue := createInteractionIssue(t, handler, "TRIPS", "Outbox latency under load", "")
			for _, body := range []string{"the outbox latency rose", "outbox latency fell again"} {
				searchComment(t, handler, issue.Key, "alice", body)
			}
			drainSearchItems(t, context.Background(), database)

			first := countedGet(t, handler, target)
			if first.Code != http.StatusOK {
				t.Fatalf("the first search answered %d: %s", first.Code, first.Body.String())
			}
			counter.take()
			response := countedGet(t, handler, target)
			trips := counter.take()
			if response.Code != http.StatusOK {
				t.Fatalf("the search answered %d: %s", response.Code, response.Body.String())
			}
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if answer.Degraded != c.degraded || len(answer.Results) == 0 {
				t.Fatalf("the search answered %d hits, degraded %q; want hits, degraded %q: the fixture no longer reaches this path",
					len(answer.Results), answer.Degraded, c.degraded)
			}
			heads := make([]string, len(trips))
			for at, statement := range trips {
				heads[at] = strings.Join(strings.Fields(statement), " ")
				if len(heads[at]) > 80 {
					heads[at] = heads[at][:80]
				}
				if lower := strings.ToLower(heads[at]); strings.HasPrefix(lower, "savepoint") || strings.Contains(lower, "rollback to savepoint") ||
					strings.HasPrefix(lower, "select numnode(") {
					t.Errorf("round trip %d is %q, which a search of the present does not send", at+1, heads[at])
				}
			}
			if len(trips) != searchPlainRoundTrips {
				t.Errorf("the search made %d round trips, want %d:\n%s", len(trips), searchPlainRoundTrips, strings.Join(heads, "\n"))
			}
		})
	}
}
