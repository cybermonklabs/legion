package embedqueue

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const smallCoverageCorpusKey = "the small coverage corpus (openSmallCoverageCorpus)"

// openSmallCoverageCorpus clones a shared template at 0.005 times production's size. The
// corpus is loaded into a copy of storetest's migrated template, which already has autovacuum
// off for embeddings so it cannot change a test's visibility map or statistics. The template
// freezes every loaded row: a later asynchronous commit in the same commit-log group could
// otherwise stop a clone's VACUUM from marking the loaded pages all-visible. If a snapshot
// prevents the first freeze from advancing relfrozenxid, wait until no unfrozen rows remain.
func openSmallCoverageCorpus(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenBuilt(t, storetest.Built{Key: smallCoverageCorpusKey, Build: func(ctx context.Context, databaseURL string) error {
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the corpus's template: %w", err)
		}
		defer database.Pool.Close()
		prose, err := repositoryProse(filepath.Join("..", "..", "..", "..", ".."))
		if err != nil {
			return err
		}
		if err := loadCoverageCorpus(ctx, databaseURL, "0.005", prose); err != nil {
			return err
		}
		testwait.Until(t, "every row of embeddings frozen in the corpus's template (the rows counted unfrozen last)", func() (int64, bool) {
			mustExec(t, database.Pool, `vacuum (freeze) embeddings`)
			var unfrozen int64
			if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings e, pg_class c
				where c.oid = 'embeddings'::regclass and age(e.xmin) <= age(c.relfrozenxid)`).Scan(&unfrozen); err != nil {
				t.Fatalf("count the rows of embeddings the template's freeze left unfrozen: %v", err)
			}
			return unfrozen, unfrozen == 0
		})
		mustExec(t, database.Pool, `analyze `+coverageScaleTables)
		return nil
	}})
}
