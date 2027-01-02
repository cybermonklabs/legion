package store

import "strings"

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
