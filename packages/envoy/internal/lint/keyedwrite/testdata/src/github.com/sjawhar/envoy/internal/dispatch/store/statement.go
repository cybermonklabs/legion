package store

// Statement is a declared SQL operation.
type Statement struct{ sql string }

// NewStatement declares an operation without executing it.
func NewStatement(name, sql string, class int) Statement { return Statement{sql: sql} }
