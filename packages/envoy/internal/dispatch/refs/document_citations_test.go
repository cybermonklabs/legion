package refs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// citationsColdPageCharge is a page read cold, the 0.687 ms a page Cloud SQL took in production,
// and citationsReadBound the most the read of what cites a document may cost with every page it
// touches charged so: half of the 2.5 s past which the transaction recipe slices a whole-table
// read, since the removal's transaction holds its other reads and its deletes beside it.
// censusRefsRows is the rows of refs on the table census of 2026-11-28 (cmd/dispatch's README).
const (
	citationsColdPageCharge = 687 * time.Microsecond
	citationsReadBound      = 1250 * time.Millisecond
	censusRefsRows          = 991424
)

// The read of what cites a document (DocumentIsCited), beside 60,000 links of other documents in
// refs, reads each of refs, block_refs and ask_block_refs through an index alone, with its values
// and under the generic plan a statement pgx caches can settle on: with sequential scans off, as a
// small fixture needs, neither plan scans any of them whole, so its cost is a few pages of each
// index whatever the tables hold, and every page it touches, charged as a cold read, stays within
// citationsReadBound. A `like` of the blocks' prefix, as legion-envoy-v36.7.0 reads them, is
// served by an index only where the plan knows the prefix, and scans each table whole under the
// generic plan; the test logs what a scan of the whole of refs would read cold at the census's
// rows, from the pages the fixture's rows take.
func TestTheReadOfWhatCitesADocumentReadsIndexesAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id)
		select 'comment', gen_random_uuid()::text, kinds.kind, 'OTHER-' || i || '/notes' || kinds.suffix || i
		from generate_series(1, 30000) i, (values ('artifact', ''), ('block', '#b')) kinds(kind, suffix)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze refs, block_refs, ask_block_refs`); err != nil {
		t.Fatal(err)
	}
	const artifactID, refKey = "00000000-0000-4000-8000-000000000001", "RMV-1/notes"
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection for the generic plan: %v", err)
	}
	defer connection.Release()
	noSeqScan := "set local enable_seqscan = off"
	plans := []struct {
		name string
		plan json.RawMessage
	}{
		{"with its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, documentCitationsQuery, []string{noSeqScan},
			artifactID, artifactID, refKey, refKey+"#", refKey+"$")},
		{"under the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, "document_citations", documentCitationsQuery,
			[]string{"uuid", "text", "text", "text", "text"},
			[]string{"'" + artifactID + "'::uuid", "'" + artifactID + "'", "'" + refKey + "'", "'" + refKey + "#'", "'" + refKey + "$'"},
			noSeqScan)},
	}
	var refsPages, refsRows float64
	if err := database.Pool.QueryRow(ctx, `select relpages::float8, reltuples::float8 from pg_class where oid = 'refs'::regclass`).Scan(&refsPages, &refsRows); err != nil {
		t.Fatal(err)
	}
	wholeRefs := refsPages / refsRows * censusRefsRows
	t.Logf("a scan of the whole of refs at the census's %d rows reads about %.0f pages, %v cold",
		censusRefsRows, wholeRefs, time.Duration(wholeRefs)*citationsColdPageCharge)
	for _, read := range plans {
		for _, table := range []string{"refs", "block_refs", "ask_block_refs"} {
			if explaintest.SeqScansRelation(t, read.plan, table) {
				t.Errorf("the read of what cites a document %s scans %s whole:\n%s", read.name, table, explaintest.Outline(t, read.plan))
			}
		}
		root := explaintest.Nodes(t, read.plan)[0]
		pages := root.SharedHitBlocks + root.SharedReadBlocks
		charge := time.Duration(pages) * citationsColdPageCharge
		t.Logf("the read of what cites a document %s touched %.0f pages, %v charged cold", read.name, pages, charge)
		if charge > citationsReadBound {
			t.Errorf("the read of what cites a document %s costs %v cold (%.0f pages), want at most %v", read.name, charge, pages, citationsReadBound)
		}
	}
}
