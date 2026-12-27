// Package supersedecases records the reviewed schema differences of superseding migrations.
package supersedecases

// Entries is keyed by the superseding migration's forward filename.
var Entries = map[string]Entry{}

// Entry holds one superseding migration's leftovers, and in Requires the landed migrations
// without which the migration it supersedes cannot run.
type Entry struct {
	Objects      []Object
	Requires     []string
	NoRowsReason string
	Losses       []Loss
	Sequences    []Sequence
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
