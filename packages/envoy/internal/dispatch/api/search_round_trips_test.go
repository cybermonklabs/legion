package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

// searchPlainRoundTrips is what a plain search of the present sends to Postgres once the server
// has read search_items ready (prepareSearchOfThePresent reads that once a process): the
// viewer's projects, the query's reading with its numnode (searchEngine.nodes), the transaction's
// begin, its settings with the bm25 read's plan settings (searchParameters.readScan), the bm25
// read, the reset of the plan settings with the bound the read left (readBM25), the capped count's
// batch and the bound the count left (countBM25), the page statement, the rollback, the marks of
// the page's posts, their authors and the search's record.
const searchPlainRoundTrips = 13

// searchMeaningRoundTrips is what the same search sends when it ranks by meaning: two more, the
// read of how its vector arms reach its projects (meaningVectorReachOf, store.ReadMeaningVectorReach)
// in its own transaction, and the page statement's bound set again after that read, so the read
// spends the one bound rather than adding to it (runMeaningSearch).
const searchMeaningRoundTrips = searchPlainRoundTrips + 2

// A plain search of the present, by keywords on a server with no embedder as the load test's
// Dispatch runs it and by meaning on one with an embedder, costs searchPlainRoundTrips round trips
// by keywords and searchMeaningRoundTrips by meaning, counted on the search's own request
// (roundTrips) after a first search has read the server's one-time readiness. Each count waits for
// the detached record insert. It sends no savepoint and no numnode statement of its own, since the
// query's reading answers it.
//
// Control: with runSearch's numnode statement sent again for a search the route read (the
// statement the reading replaced), each search made one round trip more and this test failed.
func TestAPlainSearchOfThePresentCostsThirteenRoundTrips(t *testing.T) {
	t.Parallel()
	const target = "/api/v1/search?q=outbox+latency"
	for _, c := range []struct {
		name     string
		embedder *fakeEmbedder
		degraded string
		trips    int
	}{
		{"keywords, no embedder", nil, contracts.SearchDegradedEmbedderUnavailable, searchPlainRoundTrips},
		{"meaning", &fakeEmbedder{vectors: map[string][]float32{"outbox latency": queryVector()}}, "", searchMeaningRoundTrips},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			counter := &roundTrips{}
			options, database := tracedIssueReadOptions(t, counter)
			options.searchItemsWorkerRuns = true
			if c.embedder != nil {
				options.embedder = c.embedder
			}
			handler, _, _, served := newRegisteredTestServer(t, options)
			// A deployment whose meaning vector fill is done, whose record each server reads once and
			// keeps (meaningVectorsFilled). Read here, before the create, whose related-item check
			// reads it under the check's own deadline and keeps a read that deadline cut off as not
			// done for a second, so no counted search reads it again.
			seedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
			if !served.meaningVectorsFilled(t.Context()) {
				t.Fatal("the server reads the meaning vector fill not done on a database whose fill is done")
			}
			issue := createInteractionIssue(t, handler, "TRIPS", "Outbox latency under load", "")
			for _, body := range []string{"the outbox latency rose", "outbox latency fell again"} {
				searchComment(t, handler, issue.Key, "alice", body)
			}
			drainSearchItems(t, context.Background(), database)

			first := countedGet(t, handler, target)
			if first.Code != http.StatusOK {
				t.Fatalf("the first search answered %d: %s", first.Code, first.Body.String())
			}
			served.detached.Wait()
			counter.take()
			response := countedGet(t, handler, target)
			served.detached.Wait()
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
				full := strings.Join(strings.Fields(statement), " ")
				heads[at] = full
				if len(heads[at]) > 80 {
					heads[at] = heads[at][:80]
				}
				if unwantedSearchRoundTrip(full) {
					t.Errorf("round trip %d is %q, which a search of the present does not send", at+1, heads[at])
				}
			}
			if len(trips) != c.trips {
				t.Errorf("the search made %d round trips, want %d:\n%s", len(trips), c.trips, strings.Join(heads, "\n"))
			}
		})
	}
}

func unwantedSearchRoundTrip(statement string) bool {
	lower := strings.ToLower(strings.Join(strings.Fields(statement), " "))
	return strings.Contains(lower, "savepoint") || strings.HasPrefix(lower, "select numnode(")
}

// A savepoint after a long setting must still be detected. The control has the same prefix
// without a savepoint and must stay quiet.
func TestSearchRoundTripCheckReadsTheWholeMessage(t *testing.T) {
	t.Parallel()
	prefix := "set local application_name = '" + strings.Repeat("x", 100) + "'"
	if unwantedSearchRoundTrip(prefix) {
		t.Fatal("control without a savepoint was rejected")
	}
	if !unwantedSearchRoundTrip(prefix + "; SAVEPOINT late") {
		t.Fatal("savepoint after the first 80 characters was missed")
	}
}

// A direct answerer search has no route reading to reuse. It must read the engine once, not
// separately read numnode and then read the engine again inside the BM25 transaction.
func TestAnswererSearchReadsItsEngineOnce(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	options.searchItemsWorkerRuns = true
	handler, _, _, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, "ENGINE", "Outbox latency", "")
	drainSearchItems(t, context.Background(), database)
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	origin := searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil))
	response, err := served.runSearch(ctx, origin, searchParameters{
		text: "outbox latency", limit: searchDefaultLimit, keywordsOnly: true,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) == 0 || response.Results[0].ID != issue.Key {
		t.Fatalf("answerer search returned %+v, want %s", response.Results, issue.Key)
	}
	served.detached.Wait()
	engines, nodes := 0, 0
	for _, statement := range counter.take() {
		if statement == searchEngineReadingSQL {
			engines++
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(statement)), "select numnode(") {
			nodes++
		}
	}
	if engines != 1 || nodes != 0 {
		t.Fatalf("answerer search sent %d engine readings and %d separate numnode reads, want 1 and 0", engines, nodes)
	}
}
