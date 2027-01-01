package docs

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestALinkThePreviousReleaseAddsBeforeThisBuildsNextVersionReachesTheStore(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()

	appendIssueEvent(t, database)
	document := createOwedDocument(t, database, service, "CORE-1", "", "overwritten", nestedSpec("overwritten"), "")
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values
			('CORE-1', '{"kind":"user","id":"Alice"}', 'A remark written before the store existed.'),
			('CORE-1', '{"kind":"session","id":"previous-release-overwritten-session"}', 'A session''s remark written before the store existed.');
		update issues set route = 'role:previous-release-overwritten-role' where key = 'CORE-1';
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

	added := moveLinkAsThePreviousRelease(t, database, service, document, "overwritten")
	if blocks, links := rowsNamingNoNode(t, database, document); links == 0 {
		t.Fatalf("the previous release's link row of %s names its node (%d block row(s) name none), so this test proves nothing", document, blocks)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, document, []model.EditOp{{
		Op: "replace", Find: "Tail of overwritten.", With: "Tail of overwritten, edited through this build.",
	}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("edit %s through this build: %v", document, err)
	}
	before := latestVersionNumber(t, service, document)
	written, err := service.NamedVersion(joined, document, "This build's version after the previous release's", model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatalf("write this build's version of %s: %v", document, err)
	}
	payload, err := json.Marshal(map[string]any{
		"artifact_id": document,
		"version":     map[string]any{"number": written.Version.Number},
	})
	if err != nil {
		t.Fatalf("encode the version event's payload: %v", err)
	}
	event := appendDocumentEvent(t, ctx, tx, "artifact.version", payload)
	if err := causeInWritePhase(joined, tx, written.Blocks, event); err != nil {
		t.Fatalf("append what this build's version of %s stated: %v", document, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit this build's version of %s: %v", document, err)
	}
	if after := latestVersionNumber(t, service, document); after == before {
		t.Fatalf("this build wrote no version of %s after the previous release's, so this test proves nothing", document)
	}
	if holder := holderOf(t, service, document, "dispatch://CORE-2"); holder != added.blockID {
		t.Fatalf("this build's version moved the mention to block %s, want it kept on %s: this test proves nothing", holder, added.blockID)
	}

	awaitedBlockIndexTick(t, service)
	drainBlockIndex(t, service, "after the previous release's version and this build's next one")
	previousLeaves()
	awaitedBlockIndexTick(t, service)
	drainBlockIndex(t, service, "after the previous release left")

	if blocks, links := rowsNamingNoNode(t, database, document); blocks+links != 0 {
		t.Errorf("%d block row(s) and %d link row(s) of document %s name no node after this build's ticks, want none: the link the previous release added keeps naming no node",
			blocks, links, document)
	}
	var asserted bool
	if err := database.Pool.QueryRow(ctx, `
		select coalesce((select asserted from graph_tuples
			where from_kind = $1 and from_id like '%#' || $2 and kind = $3 and to_kind = $4 and to_id = $5
			order by seq desc limit 1), false)
	`, refs.BlockNodeKind, added.blockID, added.kind, added.toKind, added.toID).Scan(&asserted); err != nil || !asserted {
		t.Errorf("the store asserts no %s %s:%s out of block %s (%v), want the link the previous release added stated",
			added.kind, added.toKind, added.toID, added.blockID, err)
	}
	requireCensusReadsZero(t, database, "after this build wrote the version after the previous release's and ticked, with no second backfill")
}
