package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAHigherRulesPassListsAndClearsALowerRulesMark(t *testing.T) {
	t.Parallel()
	database, lower := blockIndexService(t)
	higher := markingRuleBuild(t, database, nextBuildCommit, lower.markingRule+1)
	v, w := lower.markingRule, higher.markingRule
	document := createOwedDocument(t, database, lower, "CORE-1", "", "lower", nestedSpec("lower"), "")
	settle(t, database, document)
	drainBlockIndex(t, lower, "seed")
	markOwed(t, database, v, document)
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

func markOwed(t *testing.T, database *store.Store, rule int, documents ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update document_block_versions set store_owed_at = now(), store_owed_rule = `+refs.OwedRuleKept("", "$2::integer")+`
		where artifact_id = any($1::uuid[])
	`, documents, rule); err != nil {
		t.Fatalf("mark %v owed at marking rule %d: %v", documents, rule, err)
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
