// Package supersedecases records the rows and reviewed differences of superseding migrations.
package supersedecases

// Entries is keyed by the superseding migration's forward filename.
var Entries = map[string]Entry{}

// Entry describes old and new rows and the differences a supersede permits.
type Entry struct {
	OldRows, NewRows, NoRowsReason string
	Objects                        []Object
	Losses                         []Loss
	Sequences                      []Sequence
	Exceptions                     []Exception
	Requires                       []string
}

// Object is an inert leftover removed only for comparison.
type Object struct {
	Name, RemoveSQL, Reason, LockReason string
	PurposefulDrop                      bool
}

// Loss names accidentally destroyed values that no remaining source can rebuild.
type Loss struct {
	Table, Where, Reason string
	Columns              []string
}

// Sequence names a stored sequence number whose numeric value can differ.
type Sequence struct {
	Name, Table, Column, Reason string
}

// Exception records the exact changed object and the supported old readers' evidence.
type Exception struct {
	Object, Review string
	Releases       []string
	Statements     []Statement
}

// Statement is an old reader's statement with exactly one expected result.
// WantRows is a JSON array of row arrays in the query's result order.
type Statement struct {
	Name, SQL, SourceFile, SourceSymbol, WantRows, WantTag, WantSQLState string
}
