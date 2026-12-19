package graphmigrationtest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const accountingReaderFile = "20261211120000_graph_fixture.up.sql"
const accountingReaderFinish = "select graph_tx_seal(); set constraints graph_transactions_close immediate;"

func accountingReaderArray(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return "array[" + strings.Join(quoted, ",") + "]::text[]"
}

func accountingReaderHeads(start, n int) []string {
	values := make([]string, n)
	for i := range values {
		values[i] = fmt.Sprintf("d#%04d", start+i)
	}
	return values
}

func accountingReaderOpen(ids []string) string {
	return `select graph_tx_open('{"kind":"migration","service":"migration:` + accountingReaderFile + `"}', '{d}'::text[], '{exclusive}'::text[], ` +
		accountingReaderArray(slices.Repeat([]string{"block"}, len(ids))) + ", " + accountingReaderArray(ids) + ");"
}

func accountingReaderLock(ids []string) string {
	return "select graph_tx_lock_nodes(" + accountingReaderArray(slices.Repeat([]string{"block"}, len(ids))) + ", " + accountingReaderArray(ids) + ");"
}

func accountingReaderAppend(n int) string {
	return "select graph_tx_append_tuples(" + accountingReaderArray(slices.Repeat([]string{"block"}, n)) + ", " +
		accountingReaderArray(slices.Repeat([]string{"d#0000"}, n)) + ", " + accountingReaderArray(slices.Repeat([]string{"title"}, n)) + ", " +
		accountingReaderArray(slices.Repeat([]string{"value"}, n)) + ", " + accountingReaderArray(slices.Repeat([]string{"v"}, n)) +
		", array[" + strings.TrimSuffix(strings.Repeat("true,", n), ",") + "]::boolean[]);"
}

func accountingReaderRefusals(sql string, version int) []string {
	return GraphMigrationRefusals(pgmigrate.Migration{Version: version, Name: accountingReaderFile, SQL: sql}, 20261210183000, false,
		map[string]string{accountingReaderFile: sha256Hex(sql)})
}

func TestGraphMigrationReaderKeepsTupleAndHeadBudgetsIndependent(t *testing.T) {
	t.Parallel()
	one := accountingReaderOpen(accountingReaderHeads(0, 1))
	heads := one + accountingReaderLock(accountingReaderHeads(1, 600)) + accountingReaderLock(accountingReaderHeads(601, 399))
	for _, row := range []struct{ name, body, refusal string }{
		{"T_1000_H_1", one + accountingReaderAppend(1000), ""},
		{"H_1000_T_1", heads + accountingReaderAppend(1), ""},
		{"both_independent_boundaries", heads + accountingReaderAppend(1000), ""},
		{"T_1001_in_bounded_calls", one + accountingReaderAppend(600) + accountingReaderAppend(401), "migration appends 1001 tuples"},
		{"H_1001_in_bounded_calls", one + accountingReaderLock(accountingReaderHeads(1, 600)) + accountingReaderLock(accountingReaderHeads(601, 400)) + accountingReaderAppend(1), "migration holds 1001 distinct node heads, above 1000"},
		{"held_rerequests_do_not_consume_H", heads + accountingReaderLock(accountingReaderHeads(0, 1000)) + accountingReaderAppend(1), ""},
		{"open_duplicates_count_once_at_close", accountingReaderOpen(slices.Repeat([]string{"d#0000"}, 1000)) + accountingReaderAppend(1000), ""},
		{"open_1001_duplicates_per_call_guard", accountingReaderOpen(slices.Repeat([]string{"d#0000"}, 1001)), "graph_tx_open writes 1001 rows of graph_node_heads"},
		{"lock_1001_held_duplicates_per_call_guard", one + accountingReaderLock(slices.Repeat([]string{"d#0000"}, 1001)), "graph_tx_lock_nodes writes 1001 rows of graph_node_heads"},
		{"append_1001_per_call_guard", one + accountingReaderAppend(1001), "graph_tx_append_tuples writes 1001 rows of graph_tuples"},
		{"documents_1000_before_deduplication", `select graph_tx_open('{"kind":"migration","service":"migration:` + accountingReaderFile + `"}', ` + accountingReaderArray(slices.Repeat([]string{"d"}, 1000)) + ", " + accountingReaderArray(slices.Repeat([]string{"exclusive"}, 1000)) + ", '{}'::text[], '{}'::text[]);", ""},
		{"documents_1001_before_deduplication", `select graph_tx_open('{"kind":"migration","service":"migration:` + accountingReaderFile + `"}', ` + accountingReaderArray(slices.Repeat([]string{"d"}, 1001)) + ", " + accountingReaderArray(slices.Repeat([]string{"exclusive"}, 1001)) + ", '{}'::text[], '{}'::text[]);", "graph_document_gates"},
	} {
		t.Run(row.name, func(t *testing.T) {
			refusals := accountingReaderRefusals(graphProtocolMarker+row.body+accountingReaderFinish, 20261211120000)
			if row.refusal == "" {
				if len(refusals) != 0 {
					t.Fatalf("independent budget positive refused: %v", refusals)
				}
			} else if !strings.Contains(strings.Join(refusals, "; "), row.refusal) {
				t.Fatalf("refusals=%v; want %q", refusals, row.refusal)
			}
		})
	}
}

// (a, b/c) and (a/b, c) join to the same kind/id string, and they are two heads: the reader counts
// H by (kind, full id) pairs, as the close does. 998 block heads, those two pairs and one lazy lock
// hold 1,001 heads, which a count of joined strings would read as 1,000.
func TestGraphMigrationReaderCountsKindAndFullIDPairs(t *testing.T) {
	t.Parallel()
	open := func(blocks int) string {
		kinds := append(slices.Repeat([]string{"block"}, blocks), "a", "a/b")
		ids := append(accountingReaderHeads(0, blocks), "b/c", "c")
		return `select graph_tx_open('{"kind":"migration","service":"migration:` + accountingReaderFile + `"}', '{d}'::text[], '{exclusive}'::text[], ` +
			accountingReaderArray(kinds) + ", " + accountingReaderArray(ids) + ");"
	}
	lock := accountingReaderLock([]string{"d#0998"})
	for _, row := range []struct{ name, body, refusal string }{
		{"H_1000_with_both_pairs", open(997) + lock + accountingReaderAppend(1), ""},
		{"H_1001_with_both_pairs", open(998) + lock + accountingReaderAppend(1), "migration holds 1001 distinct node heads, above 1000"},
	} {
		t.Run(row.name, func(t *testing.T) {
			refusals := accountingReaderRefusals(graphProtocolMarker+row.body+accountingReaderFinish, 20261211120000)
			if row.refusal == "" {
				if len(refusals) != 0 {
					t.Fatalf("1,000 distinct pairs refused: %v", refusals)
				}
			} else if !strings.Contains(strings.Join(refusals, "; "), row.refusal) {
				t.Fatalf("refusals=%v; want %q", refusals, row.refusal)
			}
		})
	}
}

func TestGraphMigrationReaderRefusesEveryTransactionControl(t *testing.T) {
	t.Parallel()
	for _, control := range []string{
		"savepoint attempted;", "release savepoint attempted;", "rollback to savepoint attempted;",
		"begin;", "start transaction;", "commit;", "rollback;", "prepare transaction 'attempted';",
		"do $$ begin commit; end $$;", "do $$ begin rollback; end $$;",
		"do $$ begin perform 1; exception when others then null; end $$;",
		"create function accounting_exception() returns void language plpgsql as $$ begin perform 1; exception when others then null; end $$;",
	} {
		t.Run(control, func(t *testing.T) {
			sql := graphProtocolMarker + accountingReaderOpen(accountingReaderHeads(0, 1)) + control + accountingReaderFinish
			if got := accountingReaderRefusals(sql, 20261211120000); !strings.Contains(strings.Join(got, "; "), "S1:") {
				t.Fatalf("transaction/subtransaction control was not named by S1: %v", got)
			}
		})
	}
}

func TestGraphMigrationReaderProtectsCountingInEveryLaterFile(t *testing.T) {
	t.Parallel()
	for _, control := range []string{
		"set track_counts = off;", "set local track_counts = off;", "reset track_counts;", "reset all;",
		"select set_config('track_counts', 'off', true);", "select pg_catalog.set_config(E'TRACK_\\x63OUNTS', 'off', false);",
		"alter system set track_counts = off;", "alter system reset track_counts;",
		"alter role accounting_role set track_counts = off;", "alter database accounting_database reset track_counts;",
		"alter role accounting_role in database accounting_database set track_counts = off;",
		"select pg_stat_reset();", "select pg_catalog.pg_stat_reset_single_table_counters('graph_tuples'::regclass);",
		"create function accounting_counts() returns void language plpgsql as $$ begin perform set_config('track_counts', 'off', true); end $$;",
		"do $$ begin if false then execute 'RESET track_counts'; end if; end $$;",
	} {
		t.Run(control, func(t *testing.T) {
			if got := accountingReaderRefusals(control, 20261211120000); !strings.Contains(strings.Join(got, "; "), "S2:") {
				t.Fatalf("later non-graph file was not refused by S2: %v", got)
			}
		})
	}
	for _, version := range []int{20261210182999, 20261210183000} {
		if got := accountingReaderRefusals("set track_counts = off; select pg_stat_reset();", version); len(got) != 0 {
			t.Fatalf("post-foundation accounting rule applied at version %d: %v", version, got)
		}
	}
}

func TestGraphMigrationReaderProtectsEveryProtocolTableFromRawWritesAndDDL(t *testing.T) {
	t.Parallel()
	for _, table := range []string{
		"graph_tuples", "graph_transactions", "graph_commit_positions", "graph_tuple_transactions", "graph_document_gates",
		"graph_node_heads", "graph_relation_heads", "graph_value_heads", "graph_head_state", "graph_horizon",
		"graph_legacy_arrivals", "graph_read_epochs", "graph_transaction_events",
	} {
		for _, operation := range []string{
			"insert into %s default values;", "update %s set ignored = 1 where false;", "delete from %s where false;",
			"merge into %s h using (select 1 as n where false) s on false when matched then delete;", "copy %s from stdin;",
		} {
			t.Run(table+"/"+operation, func(t *testing.T) {
				if got := accountingReaderRefusals(fmt.Sprintf(operation, table), 20261211120000); !strings.Contains(strings.Join(got, "; "), "S4:") {
					t.Fatalf("raw/zero-row protocol write was not named by S4: %v", got)
				}
			})
		}
		if table != "graph_tuples" {
			if got := accountingReaderRefusals("alter table "+table+" add column ignored integer;", 20261211120000); !strings.Contains(strings.Join(got, "; "), "S3:") {
				t.Fatalf("protocol DDL on %s was not named by S3: %v", table, got)
			}
		}
	}
}

func TestGraphMigrationReaderLeavesAccountingWordsAndOrdinaryFilesAlone(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"select 'SAVEPOINT attempt; EXCEPTION; SET track_counts = off; pg_stat_reset(); DROP TABLE graph_transactions';",
		"-- RESET track_counts; pg_stat_reset();\nselect 1;",
		"set local application_name = 'track_counts'; select current_setting('track_counts');",
		"do $$ begin raise notice 'EXCEPTION; pg_stat_reset()'; end $$;",
		"do $$ begin perform 1; exception when others then null; end $$;",
		"create function ordinary_exception() returns void language plpgsql as $$ begin perform 1; exception when others then null; end $$;",
		"begin; savepoint ordinary; release savepoint ordinary; rollback;",
		"alter table ordinary_table add column graph_transactions text;",
		"delete from ordinary_table where false;",
		"create function ordinary_function() returns integer language sql as $$ select 1 $$; alter function ordinary_function() volatile;",
	} {
		if got := accountingReaderRefusals(sql, 20261211120000); len(got) != 0 {
			t.Errorf("ordinary operation or source data refused for %q: %v", sql, got)
		}
	}
}
