package store

import "regexp"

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
