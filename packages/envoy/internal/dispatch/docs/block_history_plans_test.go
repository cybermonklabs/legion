package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestEachBlockHistoryStatementReadsThroughItsKeys holds the own statements of
// firstVersionAuthors and extendTaskRunsFromBlockIndex to the history's key under both
// prepared-plan modes, before and after the contract migrations. The seeded document's first
// version names a session, so both phases must return that author for its list, a kept item and
// a deleted item; and both must return the same recorded texts of a kept item and a deleted item,
// which are no plan tasks, so the statement's rows are compared and not the runs. A text-only read
// is the control.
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
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from document_block_history where text like '%écrit%'`}
	before := map[string]string{}
	for _, phase := range []struct{ name, table string }{
		{"before the contract migrations", refstest.BlockTextsTable},
		{"after the contract migrations", refstest.BlockSpansTable},
	} {
		t.Run(phase.name, func(t *testing.T) {
			if phase.table == refstest.BlockSpansTable {
				refstest.ApplyContract(t, database.Pool)
			}
			for _, read := range []struct {
				name string
				of   func(*testing.T, *store.Store, string) (explaintest.Statement, string)
			}{{"firstVersionAuthors", seededFirstVersionAuthors}, {"extendTaskRunsFromBlockIndex", seededTaskTexts}} {
				statement, answer := read.of(t, database, document.ID)
				if earlier, answered := before[read.name]; answered && answer != earlier {
					t.Errorf("%s answers otherwise after the contract migrations:\n%s\nbefore:\n%s", read.name, answer, earlier)
				}
				before[read.name] = answer
				for _, mode := range explaintest.PlanCacheModes {
					subject := fmt.Sprintf("%s %s, under %s,", read.name, phase.name, mode)
					plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
					refstest.RequireReadThroughItsKey(t, keys, plan, phase.table, subject)
				}
			}
			for _, mode := range explaintest.PlanCacheModes {
				subject := fmt.Sprintf("a read of the block history by its text %s, under %s,", phase.name, mode)
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
				explaintest.RequireControlFails(t, subject, "a read by text", "a keyed history read from a full scan", plan,
					func(tb testing.TB) { refstest.RequireReadThroughItsKey(tb, keys, plan, phase.table, subject) })
			}
		})
	}
}

func seededFirstVersionAuthors(t *testing.T, database *store.Store, document string) (explaintest.Statement, string) {
	t.Helper()
	blocks := []string{refstest.SeededList, refstest.SeededItem(3), refstest.SeededItem(8)}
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

func seededTaskTexts(t *testing.T, database *store.Store, document string) (explaintest.Statement, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reading the seeded items' texts: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	recorded := &explaintest.RecordedTx{Tx: tx}
	kept, deleted := refstest.SeededItem(3), refstest.SeededItem(8)
	starts := map[string]int{kept: refstest.SeededVersions, deleted: refstest.SeededVersions}
	if _, err := extendTaskRunsFromBlockIndex(ctx, recorded, document, refstest.SeededVersions, starts); err != nil {
		t.Fatalf("read the seeded items as plan tasks: %v", err)
	}
	statement := recorded.Holding(t, "left(text, $4)")
	rows, err := tx.Query(ctx, statement.SQL, statement.Args...)
	if err != nil {
		t.Fatalf("read the seeded items' texts: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var block string
		var version int
		var head *string
		if err := row.Scan(&block, &version, &head); err != nil {
			return "", err
		}
		if head == nil {
			return fmt.Sprintf("%s@v%d holds no text", block, version), nil
		}
		return fmt.Sprintf("%s@v%d: %q", block, version, *head), nil
	})
	if err != nil {
		t.Fatalf("read the seeded items' texts: %v", err)
	}
	for _, want := range []string{kept + "@v3: \"Item 3 of history-001", fmt.Sprintf("%s@v%d holds no text", deleted, refstest.SeededVersions)} {
		if !slices.ContainsFunc(read, func(row string) bool { return strings.HasPrefix(row, want) }) {
			t.Fatalf("the seeded items' texts hold no row that starts %q:\n%s", want, strings.Join(read, "\n"))
		}
	}
	return statement, strings.Join(read, "\n")
}
