package api

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestSearchLatencyOnCorpus measures GET /api/v1/search in the builds Job as the evaluation
// account, against the copy that scripts/corpus-copy.sh restores there. It logs p50, p95 and
// maximum latency. It sets no absolute bound: latency depends on the machine and its load.
// scripts/search-latency-compare.sh runs this test from both checkouts alternately against the
// same copy and gates on the difference. The test skips without the copy's database URL.
func TestSearchLatencyOnCorpus(t *testing.T) {
	t.Parallel()
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_BENCH_DATABASE_URL must point at a restored corpus copy")
	}

	handler := newCorpusSearchHandler(t, databaseURL)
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
		assertCorpusSearchOK(t, handler, term)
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

func newCorpusSearchHandler(t *testing.T, databaseURL string) http.Handler {
	t.Helper()
	ctx := context.Background()
	database, readGate, err := openWithItsHistoryGate(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open corpus database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate corpus database: %v", err)
	}
	// A search of the present reads the search indexes, which a boot builds after its migrations
	// (store.BuildSearchIndexes).
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes on the corpus database: %v", err)
	}
	if err := readGate(ctx); err != nil {
		t.Fatalf("read the corpus database's history fills: %v", err)
	}

	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: broker, Origins: testOrigins, Settle: time.Hour,
	})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Listen:      storetest.ListenerPool(t, database.Pool),
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
	})
	if err != nil {
		t.Fatalf("create corpus API dependencies: %v", err)
	}

	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	return mux
}

func assertCorpusSearchOK(t *testing.T, handler http.Handler, term string) {
	t.Helper()
	response := searchRequest(t, handler, url.Values{"q": {term}}.Encode())
	if response.Code != http.StatusOK {
		t.Fatalf("search %q: status=%d body=%s", term, response.Code, response.Body.String())
	}
}
