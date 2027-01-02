package store

import (
	"regexp"
	"strings"
)

// Key is a column of a table and the SQL of the value that a read searches it for.
type Key struct{ Column, Value string }

// RowByKey is RowByKeys for one column.
func RowByKey(table, alias, column, value string) string {
	return RowByKeys(table, alias, Key{Column: column, Value: value})
}

// RowByKeys is the from list of a read that finds rows of table, named alias, by keys. It computes the values in a subquery of
// its own before it compares: under a row policy PostgreSQL searches an index only with a value that is already computed, so a
// cast or a function inside the comparison reads the whole table.
func RowByKeys(table, alias string, keys ...Key) string {
	values, equal := make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		values[i] = key.Value + ` as ` + key.Column
		equal[i] = alias + `.` + key.Column + ` = ` + alias + `_key.` + key.Column
	}
	return `(select ` + strings.Join(values, `, `) + ` offset 0) ` + alias + `_key join ` + table + ` ` + alias + ` on ` + strings.Join(equal, ` and `)
}

var searchableValue = regexp.MustCompile(`^(?:\$\d+(?:::[a-z]+(?:\[\])?)*|[a-z_]\w*(?:\.[a-z_]\w*)?|'[^']*')$`)

// SearchValue is the SQL expression value in the form that PostgreSQL can search an index with on a table that has a row
// policy: value itself where it is a column, a parameter or a literal, and otherwise a subquery that computes it first. Under a
// policy, PostgreSQL takes no condition into an index that applies a function or a cast to a column of an outer query, and
// reads every row that the rest of the condition leaves.
//
// It serves a scalar subquery, a lateral read that has offset 0, limit or distinct on, and an exists that ends in offset 0.
// PostgreSQL pulls every other lateral read and exists, one with a limit too, up into a join. In a join it computes the value on
// the far side and searches no index by it: there a subquery with offset 0 computes the value as a column of its own (RowByKeys).
func SearchValue(value string) string {
	if searchableValue.MatchString(value) {
		return value
	}
	return SearchDerived(value)
}

// SearchDerived is SearchValue for a column of a subquery or a view. PostgreSQL can put the expression behind such a column in its
// place, so it is computed first as an expression is.
func SearchDerived(value string) string {
	return `(select ` + value + `)`
}
