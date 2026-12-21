package store_test

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryMessageColumnHasItsCommentColumn holds storetest.MovedPairs to the schema the
// migrations leave: each table and column a pair names is one the catalog holds, the comment side's
// included; each column of a table a pair keeps apart from its twin's table is named by a pair;
// each column of a table that keeps both twins whose name names a message is named by a pair; and
// each table that holds a message, by its name or by a message_id or question_message column, is
// on the message side of a pair. So a later message column, or a table that names a message, fails
// here until its pair says how its twin is kept. Production change that fails it: a migration that
// adds a column to a message table, or a table with a message_id column, with no pair beside it;
// and, until the comment side of every message column is migrated, each comment-side column the
// pairs name.
func TestEveryMessageColumnHasItsCommentColumn(t *testing.T) {
	t.Parallel()
	catalog := readMovedCatalog(t, store.OpenLatestMigratedTestStore(t))

	named := map[string]map[string]bool{}
	name := func(table, column string) {
		if named[table] == nil {
			named[table] = map[string]bool{}
		}
		named[table][column] = true
	}
	// apart holds each table a pair keeps apart from its twin's table, every column of which is a
	// column of the pair; together, each table that holds a row and its twin.
	apart, together := map[string]bool{}, map[string]bool{}
	for _, pair := range storetest.MovedPairs {
		if pair.MessageTable == pair.CommentTable {
			together[pair.MessageTable] = true
		} else {
			apart[pair.MessageTable], apart[pair.CommentTable] = true, true
		}
		for _, side := range movedSides(pair) {
			columns, ok := catalog[side.table]
			if !ok {
				t.Errorf("%s: the catalog holds no table %s, the pair's %s side", pair.Name(), side.table, side.name)
				continue
			}
			for _, column := range side.columns {
				name(side.table, column)
				if !columns[column] {
					t.Errorf("%s: the catalog holds no column %s.%s, which the pair names on its %s side", pair.Name(), side.table, column, side.name)
				}
			}
		}
	}

	for _, table := range slices.Sorted(maps.Keys(apart)) {
		for _, column := range slices.Sorted(maps.Keys(catalog[table])) {
			if !named[table][column] {
				t.Errorf("%s.%s: no pair of storetest.MovedPairs names the column, so no rule says how its twin is kept", table, column)
			}
		}
	}
	for _, table := range slices.Sorted(maps.Keys(together)) {
		for _, column := range slices.Sorted(maps.Keys(catalog[table])) {
			if strings.Contains(column, "message") && !named[table][column] {
				t.Errorf("%s.%s: the column names a message, and no pair of storetest.MovedPairs names it", table, column)
			}
		}
	}

	paired := map[string]bool{}
	for _, pair := range storetest.MovedPairs {
		paired[pair.MessageTable] = true
	}
	for _, table := range slices.Sorted(maps.Keys(catalog)) {
		columns := catalog[table]
		holds := strings.HasPrefix(table, "message") || columns["message_id"] || columns["question_message"]
		if holds && !paired[table] {
			t.Errorf("%s: the table holds a message, and no pair of storetest.MovedPairs has it on its message side", table)
		}
	}
}

// movedSide is one side of a pair: its table and every column the pair names there.
type movedSide struct {
	name    string
	table   string
	columns []string
}

// movedColumnName matches a key that is a column of its table, not an SQL expression over its row.
var movedColumnName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// movedSides is the message side and the comment side of pair, each with every column the pair
// names on it: each key that is a column, each column of a MovedColumn, and each default.
func movedSides(pair storetest.MovedPair) [2]movedSide {
	sides := [2]movedSide{{name: "message", table: pair.MessageTable}, {name: "comment", table: pair.CommentTable}}
	for index, keys := range [2][]string{pair.MessageKey, pair.CommentKey} {
		for _, key := range keys {
			if movedColumnName.MatchString(key) {
				sides[index].columns = append(sides[index].columns, key)
			}
		}
	}
	for _, column := range pair.Columns {
		if column.MessageColumn != "" {
			sides[0].columns = append(sides[0].columns, column.MessageColumn)
		}
		if column.CommentColumn != "" {
			sides[1].columns = append(sides[1].columns, column.CommentColumn)
		}
	}
	for _, qualified := range slices.Sorted(maps.Keys(pair.Defaults)) {
		table, column, _ := strings.Cut(qualified, ".")
		for index := range sides {
			if sides[index].table == table {
				sides[index].columns = append(sides[index].columns, column)
			}
		}
	}
	for index := range sides {
		slices.Sort(sides[index].columns)
		sides[index].columns = slices.Compact(sides[index].columns)
	}
	return sides
}

// readMovedCatalog is every column of every table of the public schema, by table.
func readMovedCatalog(t *testing.T, database *store.Store) map[string]map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.table_name, c.column_name
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatalf("read the catalog's columns: %v", err)
	}
	defer rows.Close()
	catalog := map[string]map[string]bool{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatalf("read a column of the catalog: %v", err)
		}
		if catalog[table] == nil {
			catalog[table] = map[string]bool{}
		}
		catalog[table][column] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the catalog's columns: %v", err)
	}
	return catalog
}
