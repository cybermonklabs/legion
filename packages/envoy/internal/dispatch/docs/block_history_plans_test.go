package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestEachBlockHistoryStatementReadsThroughItsKeys holds firstVersionAuthors' own statement to
// the history's key under both prepared-plan modes, before and after the contract migrations.
// The seeded document's first version names a session, so both phases must return that author
// for its list, a kept item and a deleted item. A text-only read is the control.
func TestEachBlockHistoryStatementReadsThroughItsKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	documents := refstest.SeedBlockHistory(t, database.Pool)
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
	refstest.RequireEverySpanReadsAsTheOldTable(t, database.Pool)
	refstest.RequireEveryOldTextHasItsSpan(t, database.Pool)
	if t.Failed() {
		t.Fatal("the seeded history is not one the contract migrations can preserve")
	}
	document := documents[0]
	if _, err := database.Pool.Exec(ctx, `
		update artifact_versions set authors = '[{"kind":"session","id":"ses_first_writer"}]'
		where artifact_id = $1::uuid and number = 1
	`, document.ID); err != nil {
		t.Fatalf("name the seeded document's first writer: %v", err)
	}
	blocks := []string{refstest.SeededList, refstest.SeededItem(3), refstest.SeededItem(8)}
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from document_block_history where text like '%écrit%'`}
	var before string
	for _, phase := range []struct{ name, table string }{
		{"before the contract migrations", refstest.BlockTextsTable},
		{"after the contract migrations", refstest.BlockSpansTable},
	} {
		t.Run(phase.name, func(t *testing.T) {
			if phase.table == refstest.BlockSpansTable {
				refstest.ApplyContract(t, database.Pool)
			}
			statement, answer := seededFirstVersionAuthors(t, database, document.ID, blocks)
			if before != "" && answer != before {
				t.Errorf("firstVersionAuthors answers otherwise after the contract migrations:\n%s\nbefore:\n%s", answer, before)
			}
			before = answer
			for _, mode := range explaintest.PlanCacheModes {
				subject := fmt.Sprintf("firstVersionAuthors %s, under %s,", phase.name, mode)
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
				refstest.RequireReadThroughItsKey(t, keys, plan, phase.table, subject)
				plan = explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
				explaintest.RequireControlFails(t, subject, "a read by text", "a keyed history read from a full scan", plan,
					func(tb testing.TB) { refstest.RequireReadThroughItsKey(tb, keys, plan, phase.table, subject) })
			}
		})
	}
}

// seededFirstVersionAuthors runs the production reader and records the statement it sends.
func seededFirstVersionAuthors(t *testing.T, database *store.Store, document string, blocks []string) (explaintest.Statement, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reading the seeded blocks' authors: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	recorded := &explaintest.RecordedTx{Tx: tx}
	authors, err := firstVersionAuthors(ctx, recorded, document, blocks)
	if err != nil {
		t.Fatalf("read the seeded blocks' first-version authors: %v", err)
	}
	if len(authors) != len(blocks) {
		t.Fatalf("read %d first-version authors, want one for each of %q", len(authors), blocks)
	}
	for _, block := range blocks {
		if author := authors[block]; author.Kind != "session" || author.ID != "ses_first_writer" {
			t.Fatalf("block %s's first-version author is %+v, want session ses_first_writer", block, author)
		}
	}
	body, err := json.Marshal(authors)
	if err != nil {
		t.Fatalf("write the seeded blocks' first-version authors: %v", err)
	}
	return recorded.Holding(t, "min(t.version)"), string(body)
}
