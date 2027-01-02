package store

import "strings"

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
