package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// A batch reads the sources of a few hundred rows, and it has half of deadlock_timeout for that. A whole read of a source
// with half a million rows does not fit.
func TestNoKeyFillPlansToReadATableWhole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const source = 500_000
	// Production holds almost 100 million graph tuples, and no other table comes near 20 million rows.
	filled := func(table string) int {
		if table == "graph_tuples" {
			return 100_000_000
		}
		return 20_000_000
	}
	// plant stores a row of any words, and a trigger that is enabled always runs under its replica role too.
	rows, err := database.Pool.Query(t.Context(), `
		select format('alter table %s drop constraint %I', conrelid::regclass, conname) from pg_constraint
		where contype = 'c' and connamespace = 'public'::regnamespace and coninhcount = 0
		union all
		select format('alter table %s disable trigger %I', tgrelid::regclass, tgname) from pg_trigger
		where tgenabled = 'A' and tgparentid = 0 and not tgisinternal`)
	if err != nil {
		t.Fatal(err)
	}
	checks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, strings.Join(checks, ";"))
	scale := func(table string, rows int) {
		changeRow(t, database, fmt.Sprintf(`select pg_restore_relation_stats('schemaname', 'public', 'relname', '%s', 'relpages', 1, 'reltuples', %d::real)`, table, rows))
	}
	stored := map[string]bool{}
	store := func(table string) {
		if class := RowSecurityClasses[table]; stored[table] || class.View {
			return
		}
		stored[table] = true
		row := map[string]any{}
		if table == "meaning_vectors" {
			row["embedding"] = make([]int, 1536)
		}
		plant(t, database, table, row)
		scale(table, source)
	}
	statements := map[string]string{}
	for _, fill := range rowSecurityKeyFills() {
		if fill.run != nil {
			continue
		}
		over, statement := fill.over, fill.statement
		if over == "" {
			over = fill.table
		}
		if statement == "" {
			if statement, err = RowSecurityClasses.fillStatement(fill.table); err != nil {
				t.Fatal(err)
			}
		}
		statements[statement] = over
		store(over)
		for _, edge := range RowSecurityClasses[fill.table].edges() {
			store(edge.Table)
		}
	}
	// An analyzed table tells PostgreSQL that an id is unique. These have no statistics, so it would expect thousands of rows
	// of one id, and a whole read that stops at the first of them would look cheap.
	changeRow(t, database, `do $$ begin
		perform pg_restore_attribute_stats('schemaname', 'public', 'relname', i.relname::text, 'attname', a.attname::text, 'inherited', false,
			'null_frac', 0::real, 'avg_width', 37, 'n_distinct', (-1)::real)
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_attribute a on a.attrelid = i.oid
		where i.relnamespace = 'public'::regnamespace and x.indnatts = 1 and pg_get_expr(x.indexprs, x.indrelid) = '(id)::text';
	end $$`)
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	wholeReads := func(over, statement string) []string {
		scale(over, filled(over))
		defer scale(over, source)
		plan := explaintest.GenericPlan(t, t.Context(), connection.Conn(), "key_fill", statement, []string{"tid", "tid"}, []string{"'(0,1)'", "'(0,2)'"})
		var read []string
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Type == "Seq Scan" && stored[node.Relation] && !slices.Contains(read, node.Relation) {
				read = append(read, node.Relation)
			}
		}
		slices.Sort(read)
		return read
	}
	const lowered = " and coalesce(t.ctid, t.ctid, t.ctid) = t.ctid"
	for statement, over := range statements {
		if read := wholeReads(over, statement); len(read) != 0 {
			t.Errorf("the fill of %s reads %v whole for each batch", over, read)
		}
		if over == "graph_tuples" {
			without := strings.Replace(statement, lowered, "", 1)
			if without == statement || len(wholeReads(over, without)) == 0 {
				t.Errorf("the fill of %s reads no table whole without%q either, so this test would not find the loss", over, lowered)
			}
		}
	}
}
