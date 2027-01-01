package textversions

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const (
	sweepPlanRows  = 20000
	sweepPlanBatch = 10
	sweepPlanReads = 30
)

// A batch of a first sweep near the end of the issues reads its keys from the sweep's cursor, not
// from the first issue.
//
// Negative control: the same read with the kind in the comparison of the cursor takes as many rows
// and reads the index entry of each row before the cursor.
func TestABatchOfTheFirstSweepReadsItsKeysFromTheCursor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'issue', lpad(n::text, 36, '0'), 'CORE', n, 1, now(), '', 'event', ''
		  from generate_series(1, $1::int) n`, sweepPlanRows); err != nil {
		t.Fatalf("seed the text versions: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.search_text_versions`); err != nil {
		t.Fatalf("vacuum the text versions: %v", err)
	}
	const fromCursor = `(t.id, t.event_seq) > ($1::text, $2::integer)`
	if !strings.Contains(sweepFromQuery, fromCursor) {
		t.Fatalf("sweepFromQuery does not hold %q, which the control replaces:\n%s", fromCursor, sweepFromQuery)
	}
	control := strings.Replace(sweepFromQuery, fromCursor, `(t.kind, t.id, t.event_seq) > ('issue', $1::text, $2::integer)`, 1)
	var cursor string
	if err := database.Pool.QueryRow(ctx, `select lpad($1::int::text, 36, '0')`, sweepPlanRows-2*sweepPlanBatch).Scan(&cursor); err != nil {
		t.Fatalf("name the cursor: %v", err)
	}
	read := func(query string) (blocks float64, outline string) {
		t.Helper()
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, query, nil, cursor, 1, sweepPlanBatch)
		outline = explaintest.Outline(t, plan)
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation != "search_text_versions" || node.Alias != "t" {
				continue
			}
			if node.Rows != sweepPlanBatch {
				t.Errorf("a batch reads %.0f keys, want %d:\n%s", node.Rows, sweepPlanBatch, outline)
			}
			return node.SharedHitBlocks + node.SharedReadBlocks, outline
		}
		t.Fatalf("the sweep reads no key of search_text_versions:\n%s", outline)
		return 0, outline
	}
	if blocks, outline := read(sweepFromQuery); blocks > sweepPlanReads {
		t.Errorf("a batch of %d keys reads %.0f pages, want at most %d:\n%s", sweepPlanBatch, blocks, sweepPlanReads, outline)
	}
	if blocks, outline := read(control); blocks <= sweepPlanReads {
		t.Errorf("the control reads %.0f pages, want more than %d, so this test cannot tell the two reads apart:\n%s", blocks, sweepPlanReads, outline)
	}
}
