package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copyRelationTuples are the kept tables with to_kind and to_id columns whose to_id is always an
// address, with the reason: a mention's far end, the kind and durable id of the node a link in the
// source's text names (refs.Target), which the reference reader writes. The text that holds the
// link stays in its own table, whose rule replaces it.
var copyRelationTuples = map[string]string{
	"refs":               "a mention of a document, ask, comment or message: to_id is the address of the node its text links to (refs.Target)",
	"block_refs":         "a mention of a document's block: to_id is the address of the node the block's text links to (refs.Target)",
	"comment_block_refs": "a mention of a comment's block: to_id is the address of the node the block's text links to (refs.Target)",
	"message_block_refs": "a mention of a message's block: to_id is the address of the node the block's text links to (refs.Target)",
	"ask_block_refs":     "a mention of an ask's block: to_id is the address of the node the block's text links to (refs.Target)",
}

// TestEveryTupleTableIsReadForPrivateValues reads from the schema every base table with to_kind
// and to_id columns that the copy keeps (a replicate or global rule; it empties the others). A
// tuple whose to_kind is 'value' holds an attribute's value itself in to_id, which may be a private
// node's text, so each such table either names its node table (ValueTuplesOf), which
// scrubPrivateValueTuples reads, or is in copyRelationTuples with the reason its to_id is always an
// address. The test fails naming each table that is neither, or both, and each classification of a
// table with no such columns.
func TestEveryTupleTableIsReadForPrivateValues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select c.table_name, array_agg(c.column_name::text order by c.column_name)
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE'
		group by c.table_name
		order by 1`)
	if err != nil {
		t.Fatalf("list the columns of public's base tables: %v", err)
	}
	columns := map[string][]string{}
	for rows.Next() {
		var table string
		var cols []string
		if err := rows.Scan(&table, &cols); err != nil {
			t.Fatal(err)
		}
		columns[table] = cols
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	tuples := map[string]bool{}
	for table, cols := range columns {
		rule := copyRules[table]
		kept := rule.Table == copyRuleReplicate || rule.Table == copyRuleGlobal
		if kept && slices.Contains(cols, "to_kind") && slices.Contains(cols, "to_id") {
			tuples[table] = true
		}
	}
	if len(tuples) == 0 {
		t.Fatal("no kept table has to_kind and to_id columns, so the test reads nothing")
	}
	t.Logf("kept tables with to_kind and to_id: %s", strings.Join(slices.Sorted(maps.Keys(tuples)), ", "))
	for _, table := range slices.Sorted(maps.Keys(tuples)) {
		nodes := copyRules[table].ValueTuplesOf
		_, relation := copyRelationTuples[table]
		switch {
		case nodes == "" && !relation:
			t.Errorf("%s has to_kind and to_id columns, and its copy rule names no node table (ValueTuplesOf) and copyRelationTuples gives no reason it holds no value: a private node's value in to_id would survive the scrub", table)
		case nodes != "" && relation:
			t.Errorf("%s names its node table %s (ValueTuplesOf) and is in copyRelationTuples too: it is one or the other", table, nodes)
		case nodes != "":
			for _, col := range []string{"kind", "id", "visibility"} {
				if !slices.Contains(columns[nodes], col) {
					t.Errorf("%s names %s as its node table (ValueTuplesOf), which has no %s column for scrubPrivateValueTuples to read", table, nodes, col)
				}
			}
		}
	}
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		if copyRules[table].ValueTuplesOf != "" && !tuples[table] {
			t.Errorf("%s names a node table (ValueTuplesOf), and it is no kept table with to_kind and to_id columns", table)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(copyRelationTuples)) {
		if !tuples[table] {
			t.Errorf("copyRelationTuples names %s, which is no kept table with to_kind and to_id columns", table)
		}
	}
}
