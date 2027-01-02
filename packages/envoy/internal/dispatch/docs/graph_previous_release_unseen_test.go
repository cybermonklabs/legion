package docs

import (
	"context"
	"io"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestAVersionThePreviousReleaseWritesWhileItHoldsTheLeaseReachesTheStore(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()

	appendIssueEvent(t, database)
	const slug = "unseen"
	document := createOwedDocument(t, database, service, "CORE-1", "", slug, nestedSpec(slug), "")
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values
			('CORE-1', '{"kind":"user","id":"Alice"}', 'A remark written before the store existed.'),
			('CORE-1', '{"kind":"session","id":"previous-release-unseen-session"}', 'A session''s remark written before the store existed.');
		update issues set route = 'role:previous-release-unseen-role' where key = 'CORE-1';
	`); err != nil {
		t.Fatalf("seed the comments and the route: %v", err)
	}
	drainBlockIndex(t, service, "seed")
	takeTheStoreOff(t, database)
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	drainBlockIndex(t, service, "the backfill's mark")
	requireCensusReadsZero(t, database, "after this build drained the backfill's mark")

	if tick := awaitedBlockIndexTick(t, service); tick.AnotherBuild || tick.Events != 0 {
		t.Fatalf("the tick with this build serving alone read %d event(s) and found another build %t, want neither", tick.Events, tick.AnotherBuild)
	}

	registerProcess(t, database, "")
	previousLeaves := registerProcess(t, database, previousReleaseCommit)
	replaced := replaceBlockAsThePreviousRelease(t, database, service, document, slug)
	created, createdHolder, _ := createAsThePreviousRelease(t, database, service, "created-unseen")
	spec, specHolder, _ := createIssueAsThePreviousRelease(t, database, service, "CORE-3", 3)
	for _, written := range []string{document, created, spec} {
		if blocksNamingNoNode(t, database, written) == 0 {
			t.Fatalf("every block row the previous release wrote of document %s names its node, so this test proves nothing", written)
		}
	}
	previousLeaves()

	tick := awaitedBlockIndexTick(t, service)
	t.Logf("the first tick after the previous release left read %d event(s), marked %d document(s), indexed %d, another build %t",
		tick.Events, tick.Marked, tick.Documents, tick.AnotherBuild)
	drainBlockIndex(t, service, "after the previous release left")

	for _, written := range []string{document, created, spec} {
		if unnamed := blocksNamingNoNode(t, database, written); unnamed != 0 {
			t.Errorf("document %s holds %d block row(s) naming no node after this build's ticks, want none: no tick of this build ran while the previous release served",
				written, unnamed)
		}
	}
	requireVersionInTheStore(t, database, document, replaced.added)
	requireDroppedBlockGone(t, database, blockAddressOf(t, database, document, replaced.dropped))
	requireVersionInTheStore(t, database, created, createdHolder)
	requireVersionInTheStore(t, database, spec, specHolder)
	requireCensusReadsZero(t, database, "after the previous release, which held the block-index lease while it served, left, with no second backfill")
}

func TestADocumentThePreviousReleaseCreatesBeforeThisBuildsFirstTickReachesTheStore(t *testing.T) {
	t.Parallel()
	database, seeder := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()

	appendIssueEvent(t, database)
	const slug = "first"
	document := createOwedDocument(t, database, seeder, "CORE-1", "", slug, nestedSpec(slug), "")
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values
			('CORE-1', '{"kind":"user","id":"Alice"}', 'A remark written before the store existed.'),
			('CORE-1', '{"kind":"session","id":"previous-release-first-session"}', 'A session''s remark written before the store existed.');
		update issues set route = 'role:previous-release-first-role' where key = 'CORE-1';
	`); err != nil {
		t.Fatalf("seed the comments and the route: %v", err)
	}
	drainBlockIndex(t, seeder, "seed")
	takeTheStoreOff(t, database)
	if _, err := database.Pool.Exec(ctx, `delete from block_index_event_cursors`); err != nil {
		t.Fatalf("take the seed's event cursor off: %v", err)
	}

	const firstBuild = "3333333333333333333333333333333333333333"
	booted := blockIndexProcess(t, database, firstBuild)
	registerProcess(t, database, firstBuild)
	previousLeaves := registerProcess(t, database, previousReleaseCommit)

	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	replaced := replaceBlockAsThePreviousRelease(t, database, seeder, document, slug)
	created, createdHolder, _ := createAsThePreviousRelease(t, database, seeder, "created-first")
	if blocksNamingNoNode(t, database, created) == 0 {
		t.Fatalf("every block row of the document the previous release created names its node, so this test proves nothing")
	}
	previousLeaves()

	tick := awaitedBlockIndexTick(t, booted)
	t.Logf("this build's first tick read %d event(s), marked %d document(s), indexed %d, another build %t",
		tick.Events, tick.Marked, tick.Documents, tick.AnotherBuild)
	drainBlockIndex(t, booted, "after the previous release left")

	if unnamed := blocksNamingNoNode(t, database, created); unnamed != 0 {
		t.Errorf("the document the previous release created after this build booted holds %d block row(s) naming no node after this build's first ticks, want none", unnamed)
	}
	requireVersionInTheStore(t, database, document, replaced.added)
	requireDroppedBlockGone(t, database, blockAddressOf(t, database, document, replaced.dropped))
	requireVersionInTheStore(t, database, created, createdHolder)
	requireCensusReadsZero(t, database, "after this build's first ticks, with no second backfill")
}
