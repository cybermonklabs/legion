package store

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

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

// MigrationFunctionClass is what a call of the SQL function name does to rows, for a function that
// a migration defines: a Write where one of the functions of that name writes, and a Lock where one
// locks and none writes. Any other name is a Read.
func MigrationFunctionClass(name string) Class {
	if _, writes := slices.BinarySearch(writingSQLFunctions, name); writes {
		return Write
	}
	if _, locks := slices.BinarySearch(lockingSQLFunctions, name); locks {
		return Lock
	}
	return Read
}
