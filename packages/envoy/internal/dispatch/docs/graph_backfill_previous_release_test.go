package docs

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestABackfillWhoseMarkThePreviousReleaseDrainedStillReachesEveryParent(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()

	const documents = 3
	for index := range documents {
		slug := fmt.Sprintf("prev%02d", index)
		id := createOwedDocument(t, database, service, "CORE-1", "", slug, nestedSpec(slug), "")
		settle(t, database, id)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values
			('CORE-1', '{"kind":"user","id":"Alice"}', 'A remark written before the store existed.'),
			('CORE-1', '{"kind":"session","id":"previous-release-session"}', 'A session''s remark written before the store existed.');
		update issues set route = 'role:previous-release-role' where key = 'CORE-1';
	`); err != nil {
		t.Fatalf("seed the comments and the route: %v", err)
	}
	drainBlockIndex(t, service, "seed")
	before := blockStates(t, database)
	if len(before) == 0 {
		t.Fatal("the seed indexed no block, so this test would prove nothing")
	}
	takeTheStoreOff(t, database)

	report, err := graphcensus.Backfill(ctx, database, io.Discard)
	if err != nil {
		t.Fatalf("backfill the store: %v", err)
	}
	blocks := backfilledKind(t, report, refs.BlockNodeKind)
	if blocks.Owed != documents || !blocks.Complete {
		t.Fatalf("the backfill wrote %#v, want %d documents marked owed and the cutover complete", blocks, documents)
	}

	if _, err := database.Pool.Exec(ctx, `
		update document_block_versions set version = null
		where artifact_id in (select artifact_id from document_blocks)`); err != nil {
		t.Fatalf("owe the backfilled documents a block index as an edit or rebuild-refs does: %v", err)
	}
	drained, err := database.Pool.Exec(ctx, `
		update document_block_versions b
		set version = (select max(v.number) from artifact_versions v where v.artifact_id = b.artifact_id)
		where b.version is null`)
	if err != nil {
		t.Fatalf("drain the mark as the previous release's block index does: %v", err)
	}
	if drained.RowsAffected() != documents {
		t.Fatalf("the previous release's pass drained %d mark(s), want the %d the backfill set", drained.RowsAffected(), documents)
	}
	var marked int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from document_block_versions
		where store_owed_at is not null and artifact_id in (select artifact_id from document_blocks)`).Scan(&marked); err != nil {
		t.Fatalf("read the backfill's own mark: %v", err)
	}
	if marked != documents {
		t.Errorf("%d backfilled document(s) still hold the backfill's own mark after the previous release drained the null version, want all %d",
			marked, documents)
	}

	drainBlockIndex(t, service, "after the previous release drained the mark")

	after := blockStates(t, database)
	for address := range after {
		if _, stated := currentBlockParent(t, database, address); !stated {
			t.Errorf("block %s states no parent: the previous release drained its document's mark, and nothing states its part_of now", address)
		}
	}
	nested := 0
	for address, was := range before {
		if !was.hasParent {
			continue
		}
		nested++
		if state := after[address]; !state.hasParent || state.parent != was.parent {
			t.Errorf("block %s has parent_block_id %q (set %t) after this build's reconciliation, want the %q the seed's own indexing gave it",
				address, state.parent, state.hasParent, was.parent)
		}
	}
	if nested == 0 {
		t.Errorf("the seed gave no block a parent, so no parent this build's reconciliation writes was compared")
	}
	census := takeStoreCensus(t, database)
	for _, kind := range census.Kinds {
		for _, difference := range kind.ReportedRows {
			t.Errorf("the census reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
		}
	}
	if census.Refused() {
		t.Fatalf("the census refused with %d difference(s) after a backfill whose mark a pod of the previous release drained, want zero",
			census.Differences())
	}
}

func TestAHigherRulesPassListsAndClearsALowerRulesMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, lower := blockIndexService(t)
	higher := markingRuleBuild(t, database, nextBuildCommit, lower.markingRule+1)
	v, w := lower.markingRule, higher.markingRule
	document := createOwedDocument(t, database, lower, "CORE-1", "", "lower", nestedSpec("lower"), "")
	settle(t, database, document)
	drainBlockIndex(t, lower, "seed")
	if _, err := database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, []string{document}, v); err != nil {
		t.Fatalf("mark %s at marking rule %d: %v", document, v, err)
	}
	row := blockRowOf(t, database, document)
	if !row.marked || row.rule != v || row.version == nil || !row.standsAt(*row.version) {
		t.Fatalf("the lower rule's mark left %s at %s, want it marked by rule %d at its stand: this test proves nothing", document, row, v)
	}
	version := *row.version
	if !listed(t, higher, document) {
		t.Errorf("a pass of marking rule %d did not list %s, whose mark is of rule %d, as owed, want it listed", w, document, v)
	}
	reconcileBlockIndex(t, higher, "")
	if blockRowOf(t, database, document).marked {
		t.Errorf("a pass of marking rule %d left %s with a mark of rule %d after it indexed the version %d, want the mark cleared", w, document, v, version)
	}
}

func restateAsThePreviousRelease(t *testing.T, database *store.Store, service *Service, document string) int {
	t.Helper()
	ctx := context.Background()
	markdown, blocks, err := service.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read %s: %v", document, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	version, versionAt, event := settleVersionAsThePreviousRelease(t, tx, document, markdown)
	indexVersionAsThePreviousRelease(t, tx, document, version, versionAt, event, markdown, blocks, nil, nil)
	if _, err := tx.Exec(ctx, `delete from refs_grammar_owed where kind = 'artifact' and id = $1::uuid`, document); err != nil {
		t.Fatalf("settle the re-index queue's row of %s as the previous release's version write does: %v", document, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return version
}

func markableDocument(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	ctx := context.Background()
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug).Scan(&document); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, 'A document.', '[{"kind":"user","id":"alice"}]')
	`, document); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	return document
}

func setBlockRow(t *testing.T, database *store.Store, document string, marked bool, rule int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update document_block_versions set version = greatest(coalesce(version, 2), 2), store_version = coalesce(store_version, 1),
			store_owed_at = case when $2::boolean then now() end, store_owed_rule = $3
		where artifact_id = $1
	`, document, marked, rule); err != nil {
		t.Fatalf("set the block index row of %s: %v", document, err)
	}
}

func listed(t *testing.T, service *Service, document string) bool {
	t.Helper()
	owed, err := service.owedDocuments(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(owed, func(listed owedDocument) bool { return listed.id == document })
}

func (row blockRowState) clearedAt(version int) bool {
	return !row.marked && row.standsAt(version)
}
