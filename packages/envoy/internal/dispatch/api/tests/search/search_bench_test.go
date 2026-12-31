//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestSearchLatencyOnCorpus(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewInteractionServer(t, nil)
	seedSearchCorpus(t, handler)
	for _, topic := range []string{
		"Dispatch orchestration",
		"Search ranking",
		"Anchor relocation",
		"Astrolabe calibration",
		"Merge queue",
		"Merge queue daemon",
		"Legion review",
		"Proof replay",
		"Document versions",
		"Smoke checks",
		"Token rotation",
	} {
		for n := 1; n <= 4; n++ {
			apitest.CreateSearchIssue(t, handler, "SRCH", fmt.Sprintf("%s report %d", topic, n),
				topic+" records what changed between the first and second check.")
		}
	}
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, database)
	buildCorpusSearchIndexes(t, ctx, database)
	measureCorpusSearch(t, handler, true)
}

// DISPATCH_BENCH_DATABASE_URL supplies a disposable corpus database restored from production data
// for the relative latency comparison of scripts/search-latency-compare.sh.
func BenchmarkSearchLatencyOnRestoredCorpus(b *testing.B) {
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		b.Fatal("DISPATCH_BENCH_DATABASE_URL must point at a disposable corpus database restored from production data")
	}
	handler := newRestoredCorpusSearchHandler(b, databaseURL)
	for range b.N {
		measureCorpusSearch(b, handler, false)
	}
}

func measureCorpusSearch(t testing.TB, handler http.Handler, seeded bool) {
	t.Helper()
	terms := []string{
		"dispatch",
		"search",
		"anchor",
		"astrolabe",
		`"merge queue" -daemon`,
		"legion",
		"proof",
		"document",
		"smoke",
		"token",
	}

	for _, term := range terms {
		warm := assertCorpusSearchOK(t, handler, term)
		if seeded && len(apitest.DecodeBody[displaymodel.SearchResponse](t, warm).Results) == 0 {
			t.Fatalf("search %q: the seeded corpus returned no hits", term)
		}
	}

	const rounds = 10
	latencies := make([]time.Duration, 0, len(terms)*rounds)
	for range rounds {
		for _, term := range terms {
			started := time.Now()
			assertCorpusSearchOK(t, handler, term)
			latencies = append(latencies, time.Since(started))
		}
	}

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[(len(latencies)-1)/2]
	p95 := latencies[(len(latencies)*95+99)/100-1]
	maximum := latencies[len(latencies)-1]
	t.Logf("search latency over %d requests: p50=%v p95=%v max=%v", len(latencies), p50, p95, maximum)
}

func newRestoredCorpusSearchHandler(t testing.TB, databaseURL string) http.Handler {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open corpus database: %v", err)
	}
	storetest.WithTestDeadline(t, database)
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate corpus database: %v", err)
	}
	buildCorpusSearchIndexes(t, ctx, database)

	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: apitest.TestOrigins, Settle: time.Hour,
	})
	apitest.ShutDownAtEnd(t, documentService)
	deps, err := api.NewDeps(api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
	})
	if err != nil {
		t.Fatalf("create corpus API dependencies: %v", err)
	}

	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}

func buildCorpusSearchIndexes(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes on the corpus database: %v", err)
	}
}

func assertCorpusSearchOK(t testing.TB, handler http.Handler, term string) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+url.Values{"q": {term}}.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search %q: status=%d body=%s", term, response.Code, response.Body.String())
	}
	return response
}
