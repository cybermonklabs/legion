package docs

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestADeferredVersionThePreviousReleaseIndexesReachesTheStore(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()

	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values
			('CORE-1', '{"kind":"user","id":"Alice"}', 'A remark written before the store existed.'),
			('CORE-1', '{"kind":"session","id":"previous-release-deferred-session"}', 'A session''s remark written before the store existed.');
		update issues set route = 'role:previous-release-deferred-role' where key = 'CORE-1';
	`); err != nil {
		t.Fatalf("seed the comments and the route: %v", err)
	}
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the comments and the route: %v", err)
	}

	document := writeDocumentThroughTheRequestPath(t, service, database, "deferred", deferredList(deferredItems))
	settle(t, database, document)
	if rows := countRows(t, database, "document_blocks", document); rows != 0 {
		t.Fatalf("the request wrote %d block rows, want none: the document is past the in-request bound and this test proves nothing", rows)
	}
	var owed, marked bool
	if err := database.Pool.QueryRow(ctx, `
		select version is null, store_owed_at is not null from document_block_versions where artifact_id = $1
	`, document).Scan(&owed, &marked); err != nil {
		t.Fatalf("read the marks the request left: %v", err)
	}
	if !owed {
		t.Fatalf("the request left the document's version standing, want it owed a block index")
	}
	if !marked {
		t.Errorf("the request that deferred the version left it without this build's own mark (store_owed_at), which the release before this one cannot drain")
	}

	markdown, blocks, err := service.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read the deferred document: %v", err)
	}
	var version int
	var versionAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		select number, created_at from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, document).Scan(&version, &versionAt); err != nil {
		t.Fatalf("read the deferred version: %v", err)
	}
	var event int64
	if err := database.Pool.QueryRow(ctx, `
		select id from events where type = 'artifact.created' and payload->'artifact'->>'id' = $1
	`, document).Scan(&event); err != nil {
		t.Fatalf("read the event that recorded the deferred version: %v", err)
	}
	if held, want := storedLinksOf(t, database, document), " mentions issue:CORE-2"; held != want {
		t.Fatalf("the request left the links [%s], want the whole text's [%s] alone: this test proves nothing", held, want)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	indexVersionAsThePreviousRelease(t, tx, document, version, versionAt, event, markdown, blocks, nil, nil)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if unnamed := blocksNamingNoNode(t, database, document); unnamed != deferredItems+1 {
		t.Fatalf("the previous release left %d block row(s) naming no node, want all %d blocks", unnamed, deferredItems+1)
	}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != version {
		t.Fatalf("the previous release left the document's blocks standing at %v, want version %d", stands, version)
	}
	if err := database.Pool.QueryRow(ctx, `
		select store_owed_at is not null from document_block_versions where artifact_id = $1
	`, document).Scan(&marked); err != nil {
		t.Fatalf("read this build's mark after the previous release's index: %v", err)
	}
	if !marked {
		t.Errorf("the document holds no mark of this build's after the previous release indexed the version, want the mark it cannot clear kept")
	}
	if before := takeStoreCensus(t, database); !before.Refused() {
		t.Fatalf("the census passes over the rows the previous release left, so this test proves nothing")
	}

	drainBlockIndex(t, service, "after the previous release indexed the deferred version")

	if unnamed := blocksNamingNoNode(t, database, document); unnamed != 0 {
		t.Errorf("%d block row(s) of the document name no node after this build drained its mark, want none", unnamed)
	}
	if held, want := storedLinksOf(t, database, document), holderOf(t, service, document, "dispatch://CORE-2")+" mentions issue:CORE-2"; held != want {
		t.Errorf("this build's drain left the links [%s], want the one of the block that cites CORE-2, [%s]", held, want)
	}
	census := takeStoreCensus(t, database)
	for _, kind := range census.Kinds {
		for _, difference := range append(append([]graphcensus.Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("the census reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
		}
	}
	if census.Refused() {
		t.Fatalf("the census refused with %d difference(s) after this build drained a version the previous release indexed first, want zero",
			census.Differences())
	}
}
