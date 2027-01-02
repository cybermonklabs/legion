package docs

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeferredVersionThePreviousReleaseIndexesAfterThisBuildsTickReadItReachesTheStore(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()

	appendIssueEvent(t, database)
	const slug = "deferred-after-read"
	document := createOwedDocument(t, database, service, "CORE-1", "", slug, nestedSpec(slug), "")
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values
			('CORE-1', '{"kind":"user","id":"Alice"}', 'A remark written before the store existed.'),
			('CORE-1', '{"kind":"session","id":"previous-release-deferred-after-read-session"}', 'A session''s remark written before the store existed.');
		update issues set route = 'role:previous-release-deferred-after-read-role' where key = 'CORE-1';
	`); err != nil {
		t.Fatalf("seed the comments and the route: %v", err)
	}
	drainBlockIndex(t, service, "seed")
	takeTheStoreOff(t, database)
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	drainBlockIndex(t, service, "the backfill's mark")
	requireCensusReadsZero(t, database, "after this build drained the backfill's mark, before any version of the previous release")
	awaitedBlockIndexTick(t, service)

	registerProcess(t, database, "")
	previousLeaves := registerProcess(t, database, previousReleaseCommit)

	deferred := deferAsThePreviousRelease(t, database, service, document, slug)
	if stands := blockIndexAt(t, database, document); stands != nil {
		t.Fatalf("the previous release's deferred version left the blocks of %s standing at %d, want them owed an index: this test proves nothing", document, *stands)
	}
	if marked := markedDocuments(t, database); marked != 0 {
		t.Fatalf("%d document(s) hold this build's mark after the previous release's deferred version, want none: this test proves nothing", marked)
	}

	if _, err := service.blockIndexHorizon().Await(testwait.Context(t)); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	var tick BlockIndexTick
	if _, err := service.readEventsAfterCursor(ctx, &tick); err != nil {
		t.Fatalf("read the events after this build's cursor: %v", err)
	}
	t.Logf("the read of the events after this build's cursor read %d event(s), marked %d document(s), another build %t",
		tick.Events, tick.Marked, tick.AnotherBuild)
	var marked bool
	if err := database.Pool.QueryRow(ctx, `
		select store_owed_at is not null from document_block_versions where artifact_id = $1
	`, document).Scan(&marked); err != nil {
		t.Fatalf("read this build's mark on document %s: %v", document, err)
	}
	if !marked {
		t.Errorf("document %s holds no mark of this build's after its tick read the event of a version still owed an index, want it marked", document)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	indexVersionAsThePreviousRelease(t, tx, document, deferred.number, deferred.at, deferred.event, deferred.markdown, deferred.blocks, nil, nil)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != deferred.number {
		t.Fatalf("the previous release's index left the blocks of %s standing at %v, want version %d: this test proves nothing", document, stands, deferred.number)
	}
	if unnamed := blocksNamingNoNode(t, database, document); unnamed != 1 {
		t.Fatalf("the previous release left %d block row(s) of %s naming no node, want the one it added: this test proves nothing", unnamed, document)
	}

	awaitedBlockIndexTick(t, service)
	drainBlockIndex(t, service, "after the previous release indexed the deferred version")
	previousLeaves()
	awaitedBlockIndexTick(t, service)
	drainBlockIndex(t, service, "after the previous release left")

	if unnamed := blocksNamingNoNode(t, database, document); unnamed != 0 {
		t.Errorf("%d block row(s) of document %s name no node after this build's tick, want none", unnamed, document)
	}
	if marked := markedDocuments(t, database); marked != 0 {
		t.Errorf("%d document(s) still hold this build's mark after the tick that drained it, want none", marked)
	}
	var refKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
		t.Fatalf("read the document's ref_key: %v", err)
	}
	addedAddress, droppedAddress := refKey+"#"+deferred.added, refKey+"#"+deferred.dropped
	if state := nodeState(t, database, addedAddress); state != graphstore.StateLive {
		t.Errorf("the node of the added block %s is %q after this build's tick, want it live", addedAddress, state)
	}
	if parent, stated := currentBlockParent(t, database, addedAddress); !stated || parent != "" {
		t.Errorf("the store states the parent block %q of the added block %s (stated: %t), want the document", parent, addedAddress, stated)
	}
	if state := nodeState(t, database, droppedAddress); state != graphstore.StateGone {
		t.Errorf("the node of the dropped block %s is %q after this build's tick, want it gone", droppedAddress, state)
	}
	if held, want := storedLinksOf(t, database, document), deferred.added+" mentions issue:CORE-2"; held != want {
		t.Errorf("document %s holds the links [%s] after this build's tick, want the added block's alone, [%s]", document, held, want)
	}
	requireCensusReadsZero(t, database, "after the previous release indexed a version this build's tick had read while it was owed, and this build ticked, with no second backfill")
}

type deferredVersion struct {
	number         int
	at             time.Time
	event          int64
	markdown       string
	blocks         []model.ArtifactBlock
	dropped, added string
}

func deferAsThePreviousRelease(t *testing.T, database *store.Store, service *Service, document, slug string) deferredVersion {
	t.Helper()
	ctx := context.Background()
	innerWords, addedWords := "Inner of "+slug, "Added to "+slug
	deferred := deferredVersion{dropped: holderOf(t, service, document, innerWords)}
	if held, want := storedLinksOf(t, database, document), deferred.dropped+" mentions issue:CORE-2"; held != want {
		t.Fatalf("document %s holds the links [%s] before the edit, want the inner paragraph's alone, [%s]", slug, held, want)
	}
	cut := false
	editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		cut = cutInnermostHolding(tree, "callout", innerWords)
		return appendBlocks(t, addedWords+", after dispatch://CORE-2.\n")(tree)
	})
	if !cut {
		t.Fatalf("no callout of %s holds %q, so the edit dropped nothing", slug, innerWords)
	}
	waitForLandedAppends(t, service, document)
	deferred.added = holderOf(t, service, document, addedWords)
	var err error
	if deferred.markdown, deferred.blocks, err = service.TextWithBlocks(ctx, document); err != nil {
		t.Fatalf("read the edited document %s: %v", slug, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	deferred.number, deferred.at, deferred.event = settleVersionAsThePreviousRelease(t, tx, document, deferred.markdown)
	if _, err := tx.Exec(ctx, `delete from refs_grammar_owed where kind = 'artifact' and id = $1::uuid`, document); err != nil {
		t.Fatalf("settle the re-index queue's row of %s as the previous release's version write does: %v", slug, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return deferred
}
