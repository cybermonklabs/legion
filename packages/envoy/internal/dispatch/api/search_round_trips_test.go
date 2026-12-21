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

// searchSplitOwnRoundTrips is what a plain search whose wide read splits (searchKindRead.run)
// sends on its own connection beyond searchPlainRoundTrips: the snapshot export (planBM25); a
// statement timeout before the first kind's list (readSearchKindPart), which replaces the one
// read; the timeout and the read of the few-title scan and the newest list; and the merge with the
// timeout before it. searchSplitExtraRoundTrips is what each extra connection sends: the batch
// that opens its transaction on the exported snapshot, the statement timeout, its part's read and
// the rollback.
const searchSplitOwnRoundTrips, searchSplitExtraRoundTrips = 6, 4

// A plain search of the present, by keywords on a server with no embedder as the load test's
// Dispatch runs it and by meaning on one with an embedder, costs searchPlainRoundTrips round trips,
// counted on the search's own request (roundTrips) after a first search has read the server's
// one-time readiness. Each count waits for the detached record insert. It sends no savepoint and
// no numnode statement of its own, since the query's reading answers it. The server runs the
// single statement (searchKindScansInline): the test runs beside others whose searches draw on the
// process-wide kind scan slots, so whether this one splits would follow them, and
// TestAPlainSplitSearchCostsItsSplitsRoundTrips counts the split.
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
			handler, _, _, served := newRegisteredTestServer(t, options)
			served.searchKindScansInline = true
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
			if len(trips) != searchPlainRoundTrips {
				t.Errorf("the search made %d round trips, want %d:\n%s", len(trips), searchPlainRoundTrips, strings.Join(heads, "\n"))
			}
		})
	}
}

// A plain search whose wide read splits costs searchPlainRoundTrips, searchSplitOwnRoundTrips more
// on its own connection, and searchSplitExtraRoundTrips for each extra connection it opens (the
// batches that import its snapshot), by keywords and by meaning, on the fixture of
// TestAPlainSearchOfThePresentCostsThirteenRoundTrips.
func TestAPlainSplitSearchCostsItsSplitsRoundTrips(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests'
	// searches draw on.
	const target = "/api/v1/search?q=outbox+latency"
	for _, c := range []struct {
		name     string
		embedder *fakeEmbedder
	}{
		{"keywords, no embedder", nil},
		{"meaning", &fakeEmbedder{vectors: map[string][]float32{"outbox latency": queryVector()}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			counter := &roundTrips{}
			options, database := tracedIssueReadOptions(t, counter)
			options.searchItemsWorkerRuns = true
			if c.embedder != nil {
				options.embedder = c.embedder
			}
			handler, _, deps, served := newRegisteredTestServer(t, options)
			issue := createInteractionIssue(t, handler, "TRIPS", "Outbox latency under load", "")
			for _, body := range []string{"the outbox latency rose", "outbox latency fell again"} {
				searchComment(t, handler, issue.Key, "alice", body)
			}
			drainSearchItems(t, context.Background(), database)
			// Each extra connection is open and idle, so the split's acquires are granted within
			// their short wait rather than falling back while a connection opens.
			warmKindScanPool(t, deps.Store, 8)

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
			extras := 0
			heads := make([]string, len(trips))
			for at, statement := range trips {
				full := strings.Join(strings.Fields(statement), " ")
				if strings.HasPrefix(full, "begin isolation level repeatable read read only; set transaction snapshot ") {
					extras++
				}
				heads[at] = full
				if len(heads[at]) > 80 {
					heads[at] = heads[at][:80]
				}
				if unwantedSearchRoundTrip(full) {
					t.Errorf("round trip %d is %q, which a search of the present does not send", at+1, heads[at])
				}
			}
			if extras == 0 {
				t.Fatalf("the search opened no extra connection, so it did not split:\n%s", strings.Join(heads, "\n"))
			}
			want := searchPlainRoundTrips + searchSplitOwnRoundTrips + searchSplitExtraRoundTrips*extras
			if len(trips) != want {
				t.Errorf("the split search made %d round trips with %d extra connections, want %d:\n%s",
					len(trips), extras, want, strings.Join(heads, "\n"))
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
