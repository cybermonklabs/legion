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

// openSmallCoverageCorpus clones a shared template at 0.005 times production's size. No
// autovacuum changes each test's visibility map and statistics. The template freezes every
// loaded row: without that, a later asynchronous commit in the same commit-log group can
// prevent a clone's VACUUM marking the loaded pages all-visible. A snapshot on the template may
// keep a first freeze from advancing relfrozenxid, so wait until the last unfrozen row is gone.
func openSmallCoverageCorpus(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, smallCoverageCorpusKey, func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the corpus's template: %w", err)
		}
		defer database.Pool.Close()
		if err := database.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate the corpus's template: %w", err)
		}
		// As a boot does after its migrations on a table this small (store.BuildSearchIndexes).
		if _, err := database.BuildSearchIndexes(ctx); err != nil {
			return fmt.Errorf("build the search indexes on the corpus's template: %w", err)
		}
		mustExec(t, database.Pool, `alter table embeddings set (autovacuum_enabled = false)`)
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
	})
}
