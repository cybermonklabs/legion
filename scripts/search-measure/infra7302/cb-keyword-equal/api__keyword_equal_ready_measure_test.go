//go:build measure && keywordequalready

package api

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
)

// TestKeywordEqualReadiesTheSeed brings the restored seed to where both builds serve from: the
// head's migrations and search indexes, the long items' word counts,
// which both builds score from, and the walk of search_word_counts, which the replacement rule
// reads. Only the head's build runs it, since a roll serves the base on the head's schema. The
// walk updates a count row once a batch and this server runs no autovacuum, so a vacuum runs beside
// it: without one the dead versions of the count rows slow every later batch.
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
	t.Log("PHASE word counts of the long items")
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil {
		t.Fatalf("reopen the word counts of another fingerprint: %v", err)
	}
	long, err := database.FillBM25CountsWhen(ctx, nil)
	if err != nil {
		t.Fatalf("count the words of the long items: %v", err)
	}
	t.Log("PHASE word counts of the projects")
	stopped, vacuumed := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stopped:
				vacuumed <- nil
				return
			case <-time.After(20 * time.Second):
			}
			if _, err := database.Pool.Exec(ctx, `vacuum public.search_word_counts`); err != nil {
				vacuumed <- err
				return
			}
		}
	}()
	counted, err := database.FillSearchWordCounts(ctx, map[string]int{})
	close(stopped)
	if err := <-vacuumed; err != nil {
		t.Fatalf("vacuum the word counts beside their walk: %v", err)
	}
	if err != nil {
		t.Fatalf("count the words of the projects: %v", err)
	}
	listed, _, err := database.SearchWordCountsOwed(ctx)
	if err != nil || listed {
		t.Fatalf("a project's word counts are still owed: %v, %v", listed, err)
	}
	t.Logf("built the search indexes %v; counted the words of %d long items and of %d items of the projects", built, long, counted)
}
