package store

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlclass"

//go:generate go run ./cmd/sqlfunctions

// Class is what a statement does to rows.
type Class = sqlclass.Class

const (
	// Read changes no row and locks none.
	Read = sqlclass.Read
	// Lock locks a row, a table or an advisory key, and changes no row.
	Lock = sqlclass.Lock
	// Write changes a row, or is a statement that the reader does not know.
	Write = sqlclass.Write
	// Copy is a COPY ... FROM.
	Copy = sqlclass.Copy
	// Bookkeeping changes rows of the request keys', the invocations' and the edit queue's own tables alone.
	Bookkeeping = sqlclass.Bookkeeping
)

// ClassOf is what sql does to rows, read from its text alone. A text of several statements has the
// class of the one that does the most, and a text that the reader cannot read is a Write.
func ClassOf(sql string) Class {
	return sqlclass.Inspect(sql, MigrationFunctionClass).SentClass()
}

// MigrationFunctionClass is what a call of the SQL function name does to rows, for a function that
// a migration defines: a Write where one of the functions of that name writes, and a Lock where one
// locks and none writes. Any other name is a Read.
func MigrationFunctionClass(name string) Class {
	if _, ok := writingSQLFunctions[name]; ok {
		return Write
	}
	if _, ok := lockingSQLFunctions[name]; ok {
		return Lock
	}
	return Read
}
