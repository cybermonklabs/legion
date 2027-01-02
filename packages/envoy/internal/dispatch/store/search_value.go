package store

import "regexp"

var computedValue = regexp.MustCompile(`^(?:\$\d+(?:::[a-z]+(?:\[\])?)*|[a-z_]\w*(?:\.[a-z_]\w*)?|'[^']*'|\(select (?s:.*))$`)

// SearchValue is the SQL expression value in the form that PostgreSQL can search an index with on a table that has a row
// policy: value itself where it is a column, a parameter or a literal, and otherwise a subquery that computes it first. Under a
// policy, PostgreSQL takes no condition into an index that applies a function or a cast to a column of an outer query, and
// reads every row that the rest of the condition leaves.
//
// It serves a scalar or lateral subquery, and an exists that ends in offset 0. In a join, PostgreSQL computes the subquery on
// the far side and searches no index: there a subquery with offset 0 computes the value as a column of its own.
func SearchValue(value string) string {
	if computedValue.MatchString(value) {
		return value
	}
	return `(select ` + value + `)`
}
