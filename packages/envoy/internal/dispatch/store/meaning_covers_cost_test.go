package store

import (
	"context"
	"testing"
)

// Unchanged external covers must not be detoasted just to claim windows. The
// direct projection is a control that the same counter sees those TOAST reads.
func TestMeaningClaimDoesNotReadUnchangedWideCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	seeded := seedMeaningWindows(t, db, "CVST", 1, 200)
	execMeaning(t, db.Pool, `update embeddings set covers=(select array_agg('b-'||md5(n::text) order by n) from generate_series(1,10000) n) where kind='document_block'`)
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	toast := func() int64 {
		t.Helper()
		if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush(); select pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		var n int64
		if err := conn.QueryRow(ctx, `select coalesce(sum(heap_blks_read+heap_blks_hit),0)::bigint from pg_statio_all_tables where relid=(select reltoastrelid from pg_class where oid='embeddings'::regclass)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := toast()
	if _, err := conn.Exec(ctx, `update embeddings set next_attempt_at=next_attempt_at+interval '1 second',attempt_count=attempt_count+1 where kind='document_block'`); err != nil {
		t.Fatal(err)
	}
	reads := toast() - before
	t.Logf("unchanged covers: %d source TOAST blocks", reads)
	if reads > 4000 {
		t.Errorf("unchanged covers read %d source TOAST blocks; want at most 4000", reads)
	}
	before = toast()
	if _, err := conn.Exec(ctx, `select cardinality(covers),array_to_string(covers,',') from embeddings where kind='document_block'`); err != nil {
		t.Fatal(err)
	}
	control := toast() - before
	if control < 10000 {
		t.Errorf("control read %d TOAST blocks; expected at least 10000", control)
	} else {
		t.Logf("control: direct projection read %d source TOAST blocks", control)
	}
	// The same detector must still copy changes to external, inline, and NULL covers.
	for _, expression := range []string{"array_append(covers, 'new')", "array['inline']", "null"} {
		execMeaning(t, db.Pool, `update embeddings set covers=`+expression+` where kind='document_block' and id=$1`, seeded.documentWindows[0])
		var equal bool
		if err := db.Pool.QueryRow(ctx, `select e.covers is not distinct from h.covers from embeddings e join meaning_halfvecs h using(kind,id) where e.kind='document_block' and e.id=$1`, seeded.documentWindows[0]).Scan(&equal); err != nil || !equal {
			t.Errorf("covers expression %s did not reach the half-vector: equal=%v error=%v", expression, equal, err)
		}
	}
}
