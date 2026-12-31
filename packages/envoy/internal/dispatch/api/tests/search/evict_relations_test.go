//go:build testhooks

package search_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// evictRelations asks again until no block is left, since PostgreSQL leaves a pinned buffer where it
// is and one eviction can so leave blocks behind.
func evictRelations(t *testing.T, database *store.Store, relations string, args ...any) {
	t.Helper()
	ctx := t.Context()
	tries := 0
	var skipped int64
	var left string
	testwait.Until(t, "shared buffers to hold no block of the evicted relations", func() (string, bool) {
		if tries++; tries == 2 {
			t.Logf("one eviction skipped %d buffers and left %s", skipped, left)
		}
		if err := database.Pool.QueryRow(ctx, `select coalesce(sum(e.buffers_skipped), 0)::bigint
			from (`+relations+`) r(relation) cross join lateral pg_buffercache_evict_relation(r.relation::regclass) e`, args...).Scan(&skipped); err != nil {
			t.Fatalf("evict the relations: %v", err)
		}
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(format('%s blocks of %s', l.blocks, l.relation::regclass), ', '), '')
			from (select r.relation, count(*) as blocks
			        from (`+relations+`) r(relation)
			        join pg_buffercache b on b.relfilenode = pg_relation_filenode(r.relation)
			       where b.reldatabase = (select d.oid from pg_database d where d.datname = current_database())
			       group by r.relation) l`, args...).Scan(&left); err != nil {
			t.Fatalf("count the blocks that an eviction left: %v", err)
		}
		return left, left == ""
	})
}
