package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type factsMarkRow struct {
	facts   *int
	version *int
	marked  *time.Time
	rule    int
}

func readFactsMark(t *testing.T, q store.Queryer, document string) factsMarkRow {
	t.Helper()
	var row factsMarkRow
	if err := q.QueryRow(context.Background(), `select facts_version, version, store_owed_at, store_owed_rule from document_block_versions where artifact_id = $1`, document).Scan(&row.facts, &row.version, &row.marked, &row.rule); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestEveryMarkingSetListPreservesActualFactsAndAnAdoptedMark(t *testing.T) {
	t.Parallel()
	for _, rule := range []int{1, 2} {
		for _, name := range []string{"owe", "rebuild", "tick", "stale", "block-batch", "old-block-batch", "version-null", "window-clear"} {
			for _, standing := range []bool{false, true} {
				t.Run(fmt.Sprintf("rule-%d/%s/marked-%t", rule, name, standing), func(t *testing.T) {
					database, service := blockIndexService(t)
					document := writeDocumentThroughTheRequestPath(t, service, database, "matrix", "A document.\n")
					ctx := context.Background()
					var mark any
					if standing {
						mark = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
					}
					if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = null, store_version = null, store_owed_at = $2, store_owed_rule = 3, facts_version = 1 where artifact_id = $1`, document, mark); err != nil {
						t.Fatal(err)
					}
					before := readFactsMark(t, database.Pool, document)
					var err error
					switch name {
					case "owe":
						_, err = database.Pool.Exec(ctx, oweDocumentIndexStatement, document, rule)
					case "rebuild":
						_, err = database.Pool.Exec(ctx, refs.RebuildMarkStatement, rule)
					case "tick":
						err = database.Pool.QueryRow(ctx, markVersionedDocuments, []string{document}, rule).Scan(new(int))
					case "stale":
						rows, queryErr := database.Pool.Query(ctx, graphcensus.StaleBatchMarkStatement, []string{document}, rule)
						if queryErr != nil {
							err = queryErr
						} else {
							_, err = pgx.CollectRows(rows, pgx.RowTo[string])
						}
					case "block-batch":
						_, err = database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, []string{document}, rule)
					case "old-block-batch":
						_, err = database.Pool.Exec(ctx, `update document_block_versions set store_owed_at = now(), store_owed_rule = case when store_owed_at is null then $2::integer else greatest(store_owed_rule, $2::integer) end where artifact_id = any($1::uuid[])`, []string{document}, rule)
					case "version-null":
						_, err = database.Pool.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1`, document)
					case "window-clear":
						_, err = database.Pool.Exec(ctx, `update document_block_versions set windows_owed_at = null where artifact_id = $1`, document)
					}
					if err != nil {
						t.Fatal(err)
					}
					after := readFactsMark(t, database.Pool, document)
					if after.facts == nil || *after.facts != 1 {
						t.Fatalf("metadata-only %s lost actual complete facts: %+v", name, after)
					}
					if standing && (after.marked == nil || after.rule != 3 || name != "old-block-batch" && !after.marked.Equal(*before.marked)) {
						t.Fatalf("%s lost the adopted higher-rule mark: before=%+v after=%+v", name, before, after)
					}
					if !standing && name != "version-null" && name != "window-clear" && !(name == "stale" && rule == 1) && (after.marked == nil || after.rule != rule) {
						t.Fatalf("%s records no new rule-%d mark: %+v", name, rule, after)
					}
				})
			}
		}
	}
}

func TestEqualTimePaymentAndRemarkKeepTheLaterStatement(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	document := writeDocumentThroughTheRequestPath(t, service, database, "equal-time", "A document.\n")
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{oweDocumentIndexStatement, []any{document, 2}},
		{refs.RevisionFenceStatement, []any{document, 1, 1}},
		{refs.CompleteFactsStatement, []any{document, 1, 2}},
		{graphcensus.BlockBatchMarkStatement, []any{[]string{document}, 3}},
		{oweDocumentIndexStatement, []any{document, 1}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	row := readFactsMark(t, tx, document)
	if row.marked == nil || row.rule != 3 || row.facts == nil || *row.facts != 1 {
		t.Fatalf("equal-time pay/re-mark lost later adopted mark or actual facts: %+v", row)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPaymentClearAndRuleFloorControlsAreObserved(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"whole", "keep-claim", "drop-rule-floor"} {
		t.Run(control, func(t *testing.T) {
			database, service := blockIndexService(t)
			document := writeDocumentThroughTheRequestPath(t, service, database, "control", "A document.\n")
			ctx := context.Background()
			if control == "keep-claim" {
				if _, err := database.Pool.Exec(ctx, `alter table document_block_versions disable trigger document_block_versions_facts_paid`); err != nil {
					t.Fatal(err)
				}
			}
			if control == "drop-rule-floor" {
				if _, err := database.Pool.Exec(ctx, `create or replace function document_block_versions_facts_paid() returns trigger language plpgsql as $$ begin if new.version is not null then new.facts_version := null; end if; return new; end; $$`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := database.Pool.Exec(ctx, oweDocumentIndexStatement, document, 1); err != nil {
				t.Fatal(err)
			}
			if err := database.Pool.QueryRow(ctx, refs.RevisionFenceStatement, document, 1, 1).Scan(new(int)); err != nil {
				t.Fatal(err)
			}
			row := readFactsMark(t, database.Pool, document)
			failed := row.facts != nil || row.marked == nil || row.rule < 2
			if failed != (control != "whole") {
				t.Fatalf("%s detection=%t row=%+v", control, failed, row)
			}
		})
	}
}

func TestMarkInsertsCannotManufactureACompleteClaim(t *testing.T) {
	t.Parallel()
	for _, rule := range []int{1, 2} {
		for _, name := range []string{"owe", "rebuild", "payment"} {
			t.Run(fmt.Sprintf("rule-%d/%s", rule, name), func(t *testing.T) {
				database, service := blockIndexService(t)
				document := writeDocumentThroughTheRequestPath(t, service, database, "absent", "A document.\n")
				ctx := context.Background()
				if _, err := database.Pool.Exec(ctx, `delete from document_block_versions where artifact_id = $1`, document); err != nil {
					t.Fatal(err)
				}
				var err error
				switch name {
				case "owe":
					_, err = database.Pool.Exec(ctx, oweDocumentIndexStatement, document, rule)
				case "rebuild":
					_, err = database.Pool.Exec(ctx, refs.RebuildMarkStatement, rule)
				case "payment":
					err = database.Pool.QueryRow(ctx, refs.RevisionFenceStatement, document, 1, rule).Scan(new(int))
				}
				if err != nil {
					t.Fatal(err)
				}
				if row := readFactsMark(t, database.Pool, document); row.facts != nil {
					t.Fatalf("%s insert manufactured facts_version %d", name, *row.facts)
				}
			})
		}
	}
}
