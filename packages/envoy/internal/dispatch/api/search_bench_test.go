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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func BenchmarkSearchLatencyOnCorpus(b *testing.B) {
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		b.Skip("DISPATCH_BENCH_DATABASE_URL must point at a restored corpus copy")
	}

	handler := newCorpusSearchHandler(b, databaseURL)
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
		assertCorpusSearchOK(b, handler, term)
	}

	const rounds = 10
	latencies := make([]time.Duration, 0, len(terms)*rounds)
	for b.Loop() {
		for range rounds {
			for _, term := range terms {
				started := time.Now()
				assertCorpusSearchOK(b, handler, term)
				latencies = append(latencies, time.Since(started))
			}
		}
	}

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[(len(latencies)-1)/2]
	p95 := latencies[(len(latencies)*95+99)/100-1]
	maximum := latencies[len(latencies)-1]
	b.Logf("search latency over %d requests: p50=%v p95=%v max=%v", len(latencies), p50, p95, maximum)
}

func newCorpusSearchHandler(t testing.TB, databaseURL string) http.Handler {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open corpus database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate corpus database: %v", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes on the corpus database: %v", err)
	}

	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: testOrigins, Settle: time.Hour,
	})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{
		Store:       database,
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

func assertCorpusSearchOK(t testing.TB, handler http.Handler, term string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+url.Values{"q": {term}}.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search %q: status=%d body=%s", term, response.Code, response.Body.String())
	}
}
