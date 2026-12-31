//go:build testhooks

package issues_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var appendWrittenIssueColumns = []string{"last_seq", "last_event_at", "last_event_at_seq", "updated_at"}

// The two indexes of issues in the listing's order (migrations 20261204123440_issues_list_order
// and 20261204123441_issues_project_list_order) hold issueListOrder: the /api/v2 page reads its
// keys through them, across every project and within one, and INFRA-7641's key statement reads
// them too. The planner reads a page through an index only where the index's key is the
// statement's order, so each index's key columns, as PostgreSQL deparses them (pg_get_indexdef),
// are compared with the order the listing writes: the `case` issueStatusCase holds,
// deparsed from an index of the test's own (deparsedIssueStatusCase), then rank, created_at and
// key, with project_key first in the project's index. A status added to model.IssueStatuses
// without a migration that builds the indexes again fails here, naming each index, rather than
// turning the page into a sort of every issue. Each index's include columns are the ones that,
// with its key, let a read of the keys answer project_key and status from the index alone, and
// parent_key too, which the Board's roots= reads on both routes; each key column is ascending
// with nulls last, as the listing reads it; neither index has a predicate;
// and no column an index covers, in its key, its expression or its include columns (pg_depend), is
// one the append writes.
func TestTheListOrderIndexesHoldTheListOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	statusCase := deparsedIssueStatusCase(t, database)
	for _, want := range []struct {
		index   string
		keys    []string
		include []string
	}{
		{"issues_list_order", []string{statusCase, "rank", "created_at", "key"}, []string{"project_key", "status", "parent_key"}},
		{"issues_project_list_order", []string{"project_key", statusCase, "rank", "created_at", "key"}, []string{"status", "parent_key"}},
	} {
		t.Run(want.index, func(t *testing.T) {
			var (
				table, method, definition string
				keyCount, columnCount     int
				options                   []int16
				predicated                bool
			)
			err := database.Pool.QueryRow(ctx, `
				select x.indrelid::regclass::text, am.amname::text, pg_get_indexdef(x.indexrelid),
				       x.indnkeyatts, x.indnatts, x.indoption::int2[], x.indpred is not null
				  from pg_index x join pg_class c on c.oid = x.indexrelid join pg_am am on am.oid = c.relam
				 where x.indexrelid = to_regclass($1)`, want.index).
				Scan(&table, &method, &definition, &keyCount, &columnCount, &options, &predicated)
			if errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the migrated database holds no index %s", want.index)
			}
			if err != nil {
				t.Fatalf("read the definition of %s: %v", want.index, err)
			}
			if table != "issues" || method != "btree" {
				t.Errorf("%s is a %s index on %s, want a btree on issues: %s", want.index, method, table, definition)
			}
			if predicated {
				t.Errorf("%s has a predicate, want none, since the page reads every issue its filters keep: %s", want.index, definition)
			}
			if slices.ContainsFunc(options, func(option int16) bool { return option != 0 }) {
				t.Errorf("%s orders a key column descending or nulls first (indoption %v), want each ascending with nulls last, as issueListOrder reads them: %s", want.index, options, definition)
			}
			rows, err := database.Pool.Query(ctx, `select pg_get_indexdef($1::regclass, n, true) from generate_series(1, $2::int) n order by n`, want.index, columnCount)
			if err != nil {
				t.Fatalf("read the columns of %s: %v", want.index, err)
			}
			columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the columns of %s: %v", want.index, err)
			}
			if keys := columns[:keyCount]; !slices.Equal(keys, want.keys) {
				t.Errorf("%s's key columns are\n%s\nwant\n%s\nthe `case` issueStatusCase holds from model.IssueStatuses, then rank, created_at and key: a status added to model.IssueStatuses needs a migration that builds %s again",
					want.index, strings.Join(keys, ", "), strings.Join(want.keys, ", "), want.index)
			}
			if include := columns[keyCount:]; !slices.Equal(include, want.include) {
				t.Errorf("%s's include columns are (%s), want (%s): with them a read of the keys answers the reader's access clause, a status filter and the Board's roots= from the index alone",
					want.index, strings.Join(include, ", "), strings.Join(want.include, ", "))
			}
			for _, column := range indexCoveredColumns(t, database.Pool, want.index) {
				if slices.Contains(appendWrittenIssueColumns, column) {
					t.Errorf("%s covers %s, which the event append's update of issues writes (QueueAppendWithLogins), so every append would write an entry into it where the update can now be heap-only: %s", want.index, column, definition)
				}
			}
		})
	}
}

func indexCoveredColumns(t *testing.T, q core.QueryerForTest, index string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select a.attname::text
		  from pg_index x join pg_attribute a on a.attrelid = x.indrelid and a.attnum = any (x.indkey)
		 where x.indexrelid = $1::regclass
		union
		select a.attname::text
		  from pg_depend d join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
		 where d.classid = 'pg_class'::regclass and d.objid = $1::regclass
		   and d.refclassid = 'pg_class'::regclass and d.refobjsubid > 0
		 order by 1`, index)
	if err != nil {
		t.Fatalf("read the columns %s covers: %v", index, err)
	}
	covered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the columns %s covers: %v", index, err)
	}
	return covered
}

func deparsedIssueStatusCase(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`create temporary table i (like issues)`,
		`create index list_order_status_case on i ((` + issuekit.IssueStatusCaseForTest + `))`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var deparsed string
	if err := tx.QueryRow(ctx, `select pg_get_indexdef('list_order_status_case'::regclass, 1, true)`).Scan(&deparsed); err != nil {
		t.Fatalf("deparse the expression issueStatusCase holds: %v", err)
	}
	return deparsed
}
