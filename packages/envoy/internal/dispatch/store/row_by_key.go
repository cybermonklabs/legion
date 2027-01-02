package store

import "strings"

// Key is a column of a table and the SQL of the value that a read searches it for.
type Key struct{ Column, Value string }

// KeyOf is the from item <alias>_key that holds keys computed in a subquery of its own, one column for each key. A
// read compares a table's columns with its columns: under a row policy PostgreSQL searches an index only with a value
// that is already computed, so a cast or a function inside the comparison reads the whole table.
func KeyOf(alias string, keys ...Key) string {
	values := make([]string, len(keys))
	for i, key := range keys {
		values[i] = key.Value + ` as ` + key.Column
	}
	return `(select ` + strings.Join(values, `, `) + ` offset 0) ` + alias + `_key`
}

// RowByKey is RowByKeys for one column.
func RowByKey(table, alias, column, value string) string {
	return RowByKeys(table, alias, Key{Column: column, Value: value})
}

// RowByKeys is the from list of a read that finds rows of table, named alias, by keys (KeyOf).
func RowByKeys(table, alias string, keys ...Key) string {
	equal := make([]string, len(keys))
	for i, key := range keys {
		equal[i] = alias + `.` + key.Column + ` = ` + alias + `_key.` + key.Column
	}
	return KeyOf(alias, keys...) + ` join ` + table + ` ` + alias + ` on ` + strings.Join(equal, ` and `)
}
