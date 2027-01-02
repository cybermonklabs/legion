package docs

import (
	"context"
	"testing"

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
	storeSeededRows(t, database, service)

	if tick := awaitedBlockIndexTick(t, service); tick.AnotherBuild || tick.Events != 0 {
		t.Fatalf("the tick with this build serving alone read %d event(s) and found another build %t, want neither", tick.Events, tick.AnotherBuild)
	}

	registerProcess(t, database, "")
	previousLeaves := registerProcess(t, database, previousReleaseCommit)
	added := moveLinkAsThePreviousRelease(t, database, service, document, slug)
	created, createdLink, _ := createAsThePreviousRelease(t, database, service, "created-unseen", added)
	spec, specLink, _ := createIssueAsThePreviousRelease(t, database, service, "CORE-3", 3, added)
	for _, written := range []string{document, created, spec} {
		if blocks, links := rowsNamingNoNode(t, database, written); blocks+links == 0 {
			t.Fatalf("every row the previous release wrote of document %s names its node, so this test proves nothing", written)
		}
	}
	previousLeaves()

	tick := awaitedBlockIndexTick(t, service)
	t.Logf("the first tick after the previous release left read %d event(s), marked %d document(s), indexed %d, another build %t",
		tick.Events, tick.Marked, tick.Documents, tick.AnotherBuild)
	drainBlockIndex(t, service, "after the previous release left")

	for _, written := range []string{document, created, spec} {
		if blocks, links := rowsNamingNoNode(t, database, written); blocks+links != 0 {
			t.Errorf("document %s holds %d block row(s) and %d link row(s) naming no node after this build's ticks, want none: no tick of this build ran while the previous release served",
				written, blocks, links)
		}
	}
	requireVersionInTheStore(t, database, document, added)
	requireVersionInTheStore(t, database, created, createdLink)
	requireVersionInTheStore(t, database, spec, specLink)
	requireCensusReadsZero(t, database, "after the previous release, which held the block-index lease while it served, left")
}
