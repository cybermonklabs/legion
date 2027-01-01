//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestALowerRulesDrainLeavesAHigherRulesMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, lower := blockIndexService(t)
	higher := markingRuleBuild(t, database, nextBuildCommit, lower.markingRule+1)
	v, w := lower.markingRule, higher.markingRule
	below := createOwedDocument(t, database, lower, "CORE-1", "", "below", nestedSpec("below"), "")
	at := createOwedDocument(t, database, lower, "CORE-1", "", "at", nestedSpec("at"), "")
	settle(t, database, below)
	settle(t, database, at)
	drainBlockIndex(t, lower, "seed")

	version := restateAsThePreviousRelease(t, database, lower, below)
	var marked int64
	if err := database.Pool.QueryRow(ctx, markVersionedDocuments, []string{below}, w).Scan(&marked); err != nil || marked != 1 {
		t.Fatalf("the marking of rule %d marked %d document(s) (%v), want the one whose stand is below its version", w, marked, err)
	}
	reconcileBlockIndex(t, lower, "")
	row := blockRowOf(t, database, below)
	if !row.marked || row.rule != w {
		t.Errorf("the drain of a build of marking rule %d cleared a mark of rule %d, want the mark left for its own rule", v, w)
	}
	if row.stand == nil || *row.stand != version {
		t.Errorf("a build of marking rule %d left the stand of %s at %s, below its version %d, under a mark of rule %d, want the version stated",
			v, below, standsText(row.stand), version, w)
	}
	if _, written := tickWrites(t, higher); !written[below] || !blockRowOf(t, database, below).clearedAt(version) {
		t.Errorf("a build of marking rule %d left the version %d of %s unwritten after the lower rule's drain, want it written", w, version, below)
	}

	if _, err := database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, []string{at}, w); err != nil {
		t.Fatalf("mark %s at marking rule %d: %v", at, w, err)
	}
	row = blockRowOf(t, database, at)
	if !row.marked || row.rule != w || row.version == nil || !row.standsAt(*row.version) {
		t.Fatalf("the higher rule's mark left %s at %s, want it marked by rule %d at its stand: this test proves nothing", at, row, w)
	}
	if listed(t, lower, at) {
		t.Errorf("a build of marking rule %d listed %s as owed, whose stand is at its version %d and whose mark is of rule %d, want it left to the build of rule %d",
			v, at, *row.version, w, w)
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryMarkingStatementKeepsOrRaisesTheRuleAsR13States(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	lowerRule := refs.BlockIndexMarkingRule
	higherRule := lowerRule + 1
	for _, statement := range []struct {
		name    string
		inserts bool
		mark    func(t *testing.T, database *store.Store, document string, rule int)
	}{
		{"markVersionedDocuments", false, func(t *testing.T, database *store.Store, document string, rule int) {
			var marked int64
			if err := database.Pool.QueryRow(ctx, markVersionedDocuments, []string{document}, rule).Scan(&marked); err != nil {
				t.Fatalf("run markVersionedDocuments: %v", err)
			}
		}},
		{"markStaleDocuments with markStaleBatch", false, func(t *testing.T, database *store.Store, document string, rule int) {
			rows, err := database.Pool.Query(ctx, graphcensus.StaleDocumentsStatement, "00000000-0000-0000-0000-000000000000", 200, rule)
			if err != nil {
				t.Fatalf("run markStaleDocuments' selection: %v", err)
			}
			batch, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("run markStaleDocuments' selection: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, graphcensus.StaleBatchMarkStatement, batch, rule); err != nil {
				t.Fatalf("run markStaleBatch: %v", err)
			}
		}},
		{"writeBlockBatch's mark", false, func(t *testing.T, database *store.Store, document string, rule int) {
			if _, err := database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, []string{document}, rule); err != nil {
				t.Fatalf("run writeBlockBatch's mark: %v", err)
			}
		}},
		{"oweDocumentIndexStatement", true, func(t *testing.T, database *store.Store, document string, rule int) {
			if err := oweDocumentIndex(ctx, database.Pool, document, rule); err != nil {
				t.Fatal(err)
			}
		}},
		{"refs.RebuildAll's mark", true, func(t *testing.T, database *store.Store, document string, rule int) {
			if _, err := database.Pool.Exec(ctx, refs.RebuildMarkStatement, rule); err != nil {
				t.Fatalf("run RebuildAll's mark: %v", err)
			}
		}},
	} {
		t.Run(statement.name, func(t *testing.T) {
			database, lower := blockIndexService(t)
			higher := markingRuleBuild(t, database, nextBuildCommit, higherRule)

			document := createOwedDocument(t, database, lower, "CORE-1", "", "kept", nestedSpec("kept"), "")
			settle(t, database, document)
			if tick := reconcileBlockIndex(t, lower, ""); tick.Documents != 1 || tick.OwedDocuments != 0 {
				t.Fatalf("seed tick = %#v, want the one document indexed and nothing owed", tick)
			}
			version := restateAsThePreviousRelease(t, database, lower, document)
			setBlockRow(t, database, document, true, higherRule)
			statement.mark(t, database, document, lowerRule)
			if row := blockRowOf(t, database, document); !row.marked || row.rule != higherRule {
				t.Errorf("%s, case i: at marking rule %d over a mark of rule %d, store_owed_rule of %s is %d, want %d kept",
					statement.name, lowerRule, higherRule, document, row.rule, higherRule)
			}
			reconcileBlockIndex(t, lower, "")
			if row := blockRowOf(t, database, document); !row.marked || row.rule != higherRule {
				t.Errorf("%s, case i: the drain of rule %d run next left %s with no mark of rule %d, want the mark left",
					statement.name, lowerRule, document, higherRule)
			}
			if _, written := tickWrites(t, higher); !written[document] || !blockRowOf(t, database, document).clearedAt(version) {
				t.Errorf("%s, case i: a build of rule %d left the version %d of %s unwritten after the drain of rule %d, want it written",
					statement.name, higherRule, version, document, lowerRule)
			}

			for index, owed := range []struct {
				name           string
				rule           int
				marked, absent bool
				held           int
			}{
				{name: "over a mark of a lower rule", rule: higherRule, marked: true, held: lowerRule},
				{name: "over a row at the default rule 1 that holds no mark", rule: higherRule, held: 1},
				{name: "over a cleared row that still holds a higher rule", rule: lowerRule, held: higherRule},
				{name: "where no row stands", rule: higherRule, absent: true},
			} {
				if owed.absent && !statement.inserts {
					continue
				}
				document := markableDocument(t, database, fmt.Sprintf("raised-%d", index))
				if owed.absent {
					if _, err := database.Pool.Exec(ctx, `delete from document_block_versions where artifact_id = $1`, document); err != nil {
						t.Fatalf("take the row of %s away: %v", document, err)
					}
				} else {
					setBlockRow(t, database, document, owed.marked, owed.held)
				}
				statement.mark(t, database, document, owed.rule)
				if row := blockRowOf(t, database, document); !row.marked || row.rule != owed.rule {
					t.Errorf("%s, case ii (%s): at marking rule %d, store_owed_rule of %s is %d, want %d",
						statement.name, owed.name, owed.rule, document, row.rule, owed.rule)
				}
			}
		})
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

func tickWrites(t *testing.T, service *Service) (BlockIndexTick, map[string]bool) {
	t.Helper()
	written := map[string]bool{}
	service.afterBlockIndexWrite = func(document string, _ int) error {
		written[document] = true
		return nil
	}
	defer func() { service.afterBlockIndexWrite = nil }()
	return reconcileBlockIndex(t, service, ""), written
}
