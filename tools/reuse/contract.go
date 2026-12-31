package reuse

import (
	"context"
	"slices"
)

// Store keeps the records of each unit and the list of the records an invalidation withdrew.
//
// A store adds a record under its own identity and replaces no other record, so two runs that
// write a record of one unit at the same time both land. It keeps the invalidation list apart from
// the records, by record identity, so a reader that starts afresh sees it.
//
// A store copies the values a caller hands it — the unit, the records and the cause — before its
// first call back into the caller, and reads them from those copies alone. It does not copy the
// answers: it asks each question when it first needs the answer, not before, and remembers that
// answer for the rest of the operation, so an Answers that edits what it was given, or the records
// a lookup returned, changes nothing the operation has read, and no question is asked twice.
//
// Invalidate withdraws every record that holds at the given answers and existed when it started,
// and any later one it happens to see while re-reading; a record added after it began may survive,
// and the caller invalidates again to withdraw that one. It stops at a cancelled context between
// records, returning what it had withdrawn, and may still ask the questions of the record in hand,
// each at most once for the whole operation. It re-reads a bounded number of times, so a writer
// that keeps adding records cannot hold it for ever.
type Store interface {
	Records(ctx context.Context, unit Unit) (RecordSet, error)
	Add(ctx context.Context, rec Record) error
	Invalidate(ctx context.Context, unit Unit, answers Answers, cause Cause) ([]RecordID, error)
	Invalidations(ctx context.Context, unit Unit) (Invalidations, error)
}

// RecordSet holds the records of one unit that a store could read, in store order, and the names of
// the records it could not read, damaged or of an unknown format.
type RecordSet struct {
	records    []Record
	unreadable []string
}

// RecordSetOf returns a set in walk order: a decision considers records[0] first. It takes its
// own copy of the records it is given.
func RecordSetOf(records ...Record) RecordSet {
	return RecordSet{records: clonedRecords(records)}
}

// RecordSetFrom returns a set of the records a store read, in walk order, and the names of the
// records of the same unit it could not read. It takes its own copy of both.
func RecordSetFrom(records []Record, unreadable []string) RecordSet {
	return RecordSet{records: clonedRecords(records), unreadable: slices.Clone(unreadable)}
}

// Records returns the readable records in walk order, newest first.
func (s RecordSet) Records() []Record { return s.records }

// Unreadable returns the names of the unit's records that the store could not read. A unit with any
// such record runs: the store cannot tell what the run behind that record read.
func (s RecordSet) Unreadable() []string { return s.unreadable }

// Cause says which run found a record wrong, at which commit, and why.
type Cause struct {
	Run    string `json:"run"`
	Commit string `json:"commit"`
	Reason string `json:"reason"`
}

// Valid reports what refuses a cause: a run, a commit or a reason that is not valid UTF-8, which
// the stored form of an invalidation cannot carry back unchanged.
func (c Cause) Valid() error {
	for what, text := range map[string]string{
		"cause run":    c.Run,
		"cause commit": c.Commit,
		"cause reason": c.Reason,
	} {
		if err := storable(what, text); err != nil {
			return err
		}
	}
	return nil
}

// Invalidations holds the cause of each record an invalidation withdrew.
type Invalidations map[RecordID]Cause

// NoInvalidations returns an empty list, which withdraws no record.
func NoInvalidations() Invalidations { return nil }

// Has reports whether a record was withdrawn.
func (i Invalidations) Has(id RecordID) bool {
	_, ok := i[id]
	return ok
}

// Cause returns why a record was withdrawn, and whether it was.
func (i Invalidations) Cause(id RecordID) (Cause, bool) {
	cause, ok := i[id]
	return cause, ok
}
