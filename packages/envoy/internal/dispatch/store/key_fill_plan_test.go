package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// A batch reads the sources of a few hundred rows, and it has half of deadlock_timeout for that. A whole read of a source
// with half a million rows does not fit.
func TestNoKeyFillPlansToReadATableWhole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const filled, source = 100_000_000, 500_000
	rows, err := database.Pool.Query(t.Context(), `select conrelid::regclass::text, quote_ident(conname) from pg_constraint
		where contype = 'c' and connamespace = 'public'::regnamespace and coninhcount = 0`)
	if err != nil {
		t.Fatal(err)
	}
	var drops []string
	for rows.Next() {
		var table, name string
		if err := rows.Scan(&table, &name); err != nil {
			t.Fatal(err)
		}
		drops = append(drops, "alter table "+table+" drop constraint "+name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, strings.Join(drops, ";"))
	scale := func(table string, rows int) {
		changeRow(t, database, fmt.Sprintf(`select pg_restore_relation_stats('schemaname', 'public', 'relname', '%s', 'relpages', 1, 'reltuples', %d::real)`, table, rows))
	}
	stored := map[string]bool{}
	store := func(table string) {
		if class := RowSecurityClasses[table]; stored[table] || class.View {
			return
		}
		stored[table] = true
		plant(t, database, table, map[string]any{})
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
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	wholeReads := func(over, statement string) []string {
		scale(over, filled)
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
	const lowered = " and coalesce(t.ctid, t.ctid) = t.ctid"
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
