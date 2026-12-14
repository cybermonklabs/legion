package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A retired document whose block index owes versions that a build before the listings table
// stored has the block sums of each of them recorded by the block-index reconciliation, which
// indexes nothing of it: its block rows, block texts, block references, mention rows and indexed
// version, the graph's nodes and tuples and the events log stay as they were. The count of owed
// documents a read of a block would parse a version of (refs.OwedUnsummedDocuments) goes from one
// to zero, and a second tick records nothing more.
func TestARetiredDocumentsUnlistedRunHasItsSumsRecordedAndIsNotIndexed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	document := writeIndexedDocument(t, database, service, "retired-sums", "First paragraph.\n")
	settle(t, database, document)
	for version := 2; version <= 4; version++ {
		uploadDocumentVersion(t, database, service, document, fmt.Sprintf("Version %d's paragraph.\n\n", version)+largeListSuffix(deferredItems))
	}
	var indexed *int
	if err := database.Pool.QueryRow(ctx, `select max(version) from document_indexed_versions where artifact_id = $1`, document).Scan(&indexed); err != nil {
		t.Fatalf("read the version the document's block index holds: %v", err)
	}
	if at := blockIndexAt(t, database, document); at != nil || indexed == nil || *indexed != 1 {
		t.Fatalf("the document's block index stands at %v holding version %v, want it owed and holding version 1", derefOrNil(at), derefOrNil(indexed))
	}
	retireAsItStands(t, database, document, "the retired document")
	// A first tick does the rest of what the store owes, the nodes of the rows these helpers write
	// with no event among it, so the tick measured below does only what a retired document's
	// unlisted versions owe.
	if settled, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, nil); err != nil || settled.Sums != 0 {
		t.Fatalf("a tick while every version is listed recorded %d sums (%v), want none", settled.Sums, err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from document_version_listings where artifact_id = $1 and version in (2, 3)`, document); err != nil {
		t.Fatalf("leave versions 2 and 3 as a build before the listings table leaves them: %v", err)
	}

	held := indexHeldOf(t, database, document)
	written := writtenCounts(t, database)
	if owed := owedUnsummedCount(t, database); owed != 1 {
		t.Fatalf("before the tick %d owed documents hold a version a read would parse, want the retired document's 1", owed)
	}
	tick, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("the tick: %v", err)
	}
	if tick.Sums != 2 || tick.OwedUnlisted != 0 {
		t.Fatalf("the tick recorded the sums of %d versions and left %d documents owing a parse, want 2 and none", tick.Sums, tick.OwedUnlisted)
	}
	if versions := summedVersions(t, database, document); !slices.Equal(versions, []int{2, 3}) {
		t.Fatalf("the tick recorded the sums of versions %v, want 2 and 3", versions)
	}
	assertSameIndex(t, held, indexHeldOf(t, database, document), "the tick", "the retired document's")
	if after := writtenCounts(t, database); after != written {
		t.Fatalf("the tick changed the graph's nodes, tuples and events from %v to %v, want none written", written, after)
	}
	again, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, nil)
	if err != nil || again.Sums != 0 || again.OwedUnlisted != 0 {
		t.Fatalf("a second tick recorded %d sums and left %d documents owing a parse (%v), want none", again.Sums, again.OwedUnlisted, err)
	}
}

// writtenCounts is how many graph nodes, graph tuples and events the store holds.
func writtenCounts(t *testing.T, database *store.Store) [3]int {
	t.Helper()
	var counts [3]int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes), (select count(*) from graph_tuples), (select count(*) from events)
	`).Scan(&counts[0], &counts[1], &counts[2]); err != nil {
		t.Fatalf("count the graph's rows and the events: %v", err)
	}
	return counts
}

// owedUnsummedCount is refs.OwedUnsummedDocuments read from the store.
func owedUnsummedCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(), refs.OwedUnsummedDocuments).Scan(&owed); err != nil {
		t.Fatalf("count the owed documents a read would parse a version of: %v", err)
	}
	return owed
}

// summedVersions is the versions of document whose block sums document_version_sums records.
func summedVersions(t *testing.T, database *store.Store, document string) []int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select version from document_version_sums where artifact_id = $1 and block_id is null order by version`, document)
	if err != nil {
		t.Fatalf("read the recorded block sums: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the recorded block sums: %v", err)
	}
	return versions
}
