//go:build measure && keywordequalready

package api

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
)

// TestKeywordEqualReadiesTheSeed brings the restored seed to where both builds serve from: the
// head's migrations and search indexes, its fill of search_items, the long items' word counts,
// which both builds score from, and the walk of search_word_counts, which the replacement rule
// reads. Only the head's build runs it, since a roll serves the base on the head's schema.
func TestKeywordEqualReadiesTheSeed(t *testing.T) {
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Fatalf("set %s to the seed", benchtime.DatabaseURLEnv)
	}
	database, ctx := benchtime.OpenStore(t, databaseURL), context.Background()
	t.Log("PHASE migrate")
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the seed: %v", err)
	}
	t.Log("PHASE search indexes")
	built, err := database.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	// A head whose main has removed the finished fill of search_items has none to run.
	if fills, held := any(database).(interface {
		FillSearchItems(context.Context) (int64, error)
	}); held {
		t.Log("PHASE search items")
		if _, err := fills.FillSearchItems(ctx); err != nil {
			t.Fatalf("fill the search items: %v", err)
		}
	}
	t.Log("PHASE word counts of the long items")
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil {
		t.Fatalf("reopen the word counts of another fingerprint: %v", err)
	}
	long, err := database.FillBM25CountsWhen(ctx, nil)
	if err != nil {
		t.Fatalf("count the words of the long items: %v", err)
	}
	t.Log("PHASE word counts of the projects")
	counted, err := database.FillSearchWordCounts(ctx, map[string]int{})
	if err != nil {
		t.Fatalf("count the words of the projects: %v", err)
	}
	listed, _, err := database.SearchWordCountsOwed(ctx)
	if err != nil || listed {
		t.Fatalf("a project's word counts are still owed: %v, %v", listed, err)
	}
	t.Logf("built the search indexes %v; counted the words of %d long items and of %d items of the projects", built, long, counted)
}
