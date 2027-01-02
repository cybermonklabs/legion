//go:build testhooks

package search_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAComparisonOneByOneTakesTheVectorInsideTheRow holds each statement that compares vectors one by one, as a
// search sends it, to item_vector. For an issue and an ask that is the vector inside the row, so the statement
// reads no page beside the rows for it. A document and a comment have none, so theirs reads embedding. Each
// answers the rows, distances and order that it answers by embedding, which is the control: it reads pages
// beside the rows for every kind.
func TestAComparisonOneByOneTakesTheVectorInsideTheRow(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	walked, walks := w.traced(t)
	exactly := &forcedWalkTracer{}
	options := filteredServerOptions(t, w.database)
	options.Clock, options.Tracer, options.MeaningVectorExactWindows = w.clock, exactly, 1<<30
	_, _, _, exact := testserver.NewRegisteredTestServer(t, options)
	for _, kind := range keptKinds {
		requireVectorsInsideTheRow(t, w.database, "the read of the "+kind+" items that a filter keeps", true, w.sent(t, walked, walks, kind, keptFilters[0]))
		walks.take()
		w.search(t, walked, keptReader, kind, keptHome, keptFilter{name: "no filter"})
		requireVectorsInsideTheRow(t, w.database, "the second comparison of the "+kind+" rows of a walk", true, walks.read(t, "/* meaning untested walk "+kind+" "))
		exactly.take()
		w.search(t, exact, keptReader, kind, keptHome, keptFilter{name: "no filter"})
		requireVectorsInsideTheRow(t, w.database, "the exact read of the "+kind+" slice", true, exactly.read(t, "/* meaning untested exact "+kind+" "))
	}

	const project = "VROW"
	all := &forcedWalkTracer{}
	v := buildVectorArmWorld(t, project, testserver.TestServerOptions{MeaningVectorArms: core.MeaningVectorArmsAll, MeaningVectorExactWindows: 1 << 30, Tracer: all})
	graphs(t, v.database)
	for _, kind := range []string{"document", "comment"} {
		all.take()
		apitest.SearchResponse(t, v.handler, "q="+searchAtCutQuery+"&project="+project+"&kind="+kind)
		requireVectorsInsideTheRow(t, v.database, "the exact read of the "+kind+" slice", false, all.read(t, "/* meaning exact "+kind+" "))
	}
}

func requireVectorsInsideTheRow(t *testing.T, database *store.Store, what string, inside bool, read sentRead) {
	t.Helper()
	run := func(sql string) (string, int64) {
		t.Helper()
		tx := vectorPartsTx(t, database, read.settings...)
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		before := pagesBesideTheVectorRows(t, tx)
		var current bool
		var rows string
		if err := tx.QueryRow(t.Context(), sql, read.Args...).Scan(&current, &rows); err != nil {
			t.Fatalf("run %s: %v", what, err)
		}
		if !current || rows == "[]" {
			t.Fatalf("%s answers no row", what)
		}
		return rows, pagesBesideTheVectorRows(t, tx) - before
	}
	byEmbedding := strings.NewReplacer("coalesce(v.item_vector, v.embedding)", "v.embedding", "coalesce(m.item_vector, m.embedding)", "m.embedding").Replace(read.SQL)
	// A walk also reads the first 1,024 numbers of each row that it hands up, and those stand beside the row.
	var walk int64
	if alone := strings.Replace(read.SQL, "coalesce(v.item_vector, v.embedding) <=> $9::vector::halfvec(1536) as meaning_exact", "($9::vector is null)::int::float8 as meaning_exact", 1); alone != read.SQL {
		_, walk = run(alone)
	}
	rows, pages := run(read.SQL)
	want, beside := run(byEmbedding)
	if beside <= walk {
		t.Fatalf("control: %s reads no page beside the rows by embedding", what)
	}
	if rows != want {
		t.Errorf("%s answers\n  %s\nwant what it answers by embedding,\n  %s", what, rows, want)
	}
	if (pages == walk) != inside {
		t.Errorf("%s reads %d pages beside the rows, want %d: %t", what, pages, walk, inside)
	}
}

func pagesBesideTheVectorRows(t *testing.T, tx pgx.Tx) int64 {
	t.Helper()
	var pages int64
	if err := tx.QueryRow(t.Context(), `select coalesce(sum(pg_stat_get_xact_blocks_fetched(c.reltoastrelid)), 0)::bigint
		from pg_inherits h join pg_class c on c.oid = h.inhrelid where h.inhparent = 'public.meaning_vectors'::regclass`).Scan(&pages); err != nil {
		t.Fatalf("count the pages read beside the rows of meaning_vectors: %v", err)
	}
	return pages
}
