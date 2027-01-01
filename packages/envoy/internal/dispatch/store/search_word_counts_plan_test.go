package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const (
	wordCountsPlanRows  = 20000
	wordCountsPlanBatch = 10
	wordCountsPlanReads = 20
)

// A batch near the end of a kind reads the kind's index from the walk's cursor, not from the kind's
// first row.
//
// Negative control: the same read with the cursor in a comparison of (kind, id) gives the same row
// and reads the index entry of each row before the cursor.
func TestABatchOfTheWordCountsWalkReadsItsEndFromTheCursor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsExec(t, store, "one kind's rows", `
		insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', lpad(n::text, 36, '0'), now(), 'comment', lpad(n::text, 36, '0'), '', ''
		  from generate_series(1, $1::int) n`, wordCountsPlanRows)
	if err := testdb.ExecSetupMaintenance(ctx, store.Pool, `vacuum analyze public.search_items`); err != nil {
		t.Fatalf("vacuum the search items: %v", err)
	}
	const rowComparison = `
		select b.id
		  from (select id
		          from search_items
		         where (kind, id) > ($1, $2)
		           and kind = $1
		         order by id
		         limit $3) b
		 order by b.id desc
		 limit 1`
	var cursor string
	if err := store.Pool.QueryRow(ctx, `select lpad($1::int::text, 36, '0')`, wordCountsPlanRows-2*wordCountsPlanBatch).Scan(&cursor); err != nil {
		t.Fatalf("name the cursor: %v", err)
	}
	read := func(query string) (end string, blocks float64, outline string) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, query, "comment", cursor, wordCountsPlanBatch).Scan(&end); err != nil {
			t.Fatalf("read the end of a batch: %v", err)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, store.Pool, query, nil, "comment", cursor, wordCountsPlanBatch)
		top := explaintest.Nodes(t, plan)[0]
		return end, top.SharedHitBlocks + top.SharedReadBlocks, explaintest.Outline(t, plan)
	}
	end, blocks, outline := read(searchWordCountsEndQuery)
	if blocks > wordCountsPlanReads {
		t.Errorf("the end of a batch of %d rows reads %.0f pages, want at most %d:\n%s", wordCountsPlanBatch, blocks, wordCountsPlanReads, outline)
	}
	controlEnd, controlBlocks, controlOutline := read(rowComparison)
	if controlEnd != end {
		t.Errorf("the control ends the batch at %s, and the walk at %s", controlEnd, end)
	}
	if controlBlocks <= wordCountsPlanReads {
		t.Errorf("the control reads %.0f pages, want more than %d, so this test cannot tell the two reads apart:\n%s", controlBlocks, wordCountsPlanReads, controlOutline)
	}
}
