// Package supersedecases records reviewed schema and baseline differences of superseding migrations.
package supersedecases

// Entries is keyed by the superseding migration's forward filename.
var Entries = map[string]Entry{}

// Entry holds one superseding migration's reviewed differences and impossible-history claims.
type Entry struct {
	Objects  []Object
	Changes  []Change
	Needs    []Need
	Baseline Baseline
}

// Need is declared by the later superseder and names an L that cannot run without an earlier L.
type Need struct {
	Landed, Requires string
}

// Change names an older-release schema change that N's own test exercises.
type Change struct {
	Name, Reason string
}

// Object is an inert leftover removed only for comparison.
type Object struct {
	Name, RemoveSQL, Reason, LockReason string
	PurposefulDrop, DroppedByMistake    bool
}

// Baseline states the finite differences accepted by the baseline upgrade proof.
type Baseline struct {
	Rows      []RowDifference
	Sequences []SequenceDifference
}

// RowDifference names one primary key and its exact stable values in both histories.
type RowDifference struct {
	Schema, Table, Reason string
	Key                   []string
	Applied, Skipped      RowState
}

// RowState distinguishes an absent row from its named PostgreSQL text values, including SQL NULL.
// An absent counterpart requires every stable non-key value of the present row.
type RowState struct {
	Present bool
	Values  map[string]*string
}

// SequenceDifference states both exact positions and every column holding the sequence's numbers.
type SequenceDifference struct {
	Name, Reason     string
	Applied, Skipped SequenceState
	Columns          []SequenceColumn
}

// SequenceState is PostgreSQL's stored position, including whether it has been drawn.
type SequenceState struct {
	LastValue int64
	IsCalled  bool
}

// SequenceColumn names a column whose numbers are compared through its sequence declaration.
type SequenceColumn struct {
	Schema, Table, Column string
}
