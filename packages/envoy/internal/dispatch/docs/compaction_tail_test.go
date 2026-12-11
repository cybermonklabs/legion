package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Compaction's tail rule touches no row younger than the tail, as its comment already promises
// (docs/compaction.go:28-31, dispatch://INFRA-7453, plan section 13). Its fold point is the
// highest eligible version below the artifact's lowest row younger than compactTail, so a writer
// whose transaction began earlier and whose row commits above a younger one - a block-id backfill
// that waited on the document's lock - cannot carry the fold through those younger rows.
//
// This is a test of new behaviour: at the base the fold point is `max(version) ... and created_at
// < now() - tail` (foldPointSQL, docs/compaction.go:40-51), which is the highest old row whatever
// stands below it, so the first row here - a young row below an old row of a higher version -
// fails at the base through the EDITCOST-EXPECTED marker: the compaction folds the young row
// away. It names no symbol only the head has.
//
// Each row writes the rows it needs and sets their created_at directly, which is the shape the
// two transactions leave behind: a row's created_at is the only thing the rule reads of it, and
// a live write's own stamp is TestALiveWritesRowsAreStampedAtTheCommit's row.
func TestTheTailRuleTouchesNoYoungerRow(t *testing.T) {
	t.Parallel()
	// A young row below an old row of a higher version: the fold point is capped below the
	// young row, so the young row and everything above it stand. This is the row the base
	// fails on.
	youngRowBelowAnOlderOne(t)
	// The backfill's shape: two of the agent's rows are young, and above them stands the old row
	// of a transaction that began before the write and committed after it.
	backfillRowAboveYoungRows(t)
	// Every row old: the fold point is the newest row, the base's own answer.
	everyRowOld(t)
}

// youngRowBelowAnOlderOne is the first row: of five stored rows, 3 is young and 1, 2, 4 and 5 are
// old, so the fold point is 2 - the highest old row below the young one - and rows 2 to 5 stand.
func youngRowBelowAnOlderOne(t *testing.T) {
	t.Helper()
	database, versioned, artifactID := newTailRuleDocument(t)
	ageUpdateVersions(t, database, artifactID, time.Hour, 1, 2, 4, 5)
	before, cursor := storedRows(t, database, artifactID), settlementCursor(t, database, artifactID)
	reading := storedReading(t, versioned, artifactID)

	result := compactUnderTail(t, versioned, artifactID)
	standing := rowVersions(storedRows(t, database, artifactID))
	if !slices.Contains(standing, 3) {
		failAsExpectedAtBase(t, "the tail rule touches no younger row", "a young row below an old row of a higher version",
			"the compaction left rows %v: the young row 3 was folded away under the old rows 4 and 5 above it, and the fold point must be 2", standing)
	}
	if result.outcome != compactCompacted || result.deleted != 1 {
		t.Fatalf("the compaction = %+v, want row 1 folded into the fold point 2 and deleted", result)
	}
	requireCompactedFrom(t, database, artifactID, before, 2, cursor)
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
	}
}

// backfillRowAboveYoungRows is the two-transaction shape of
// TestAWindowCommitIsMeasuredOnTheStoredPrefix: rows 3 and 4 are the agent's write, stamped at
// its commit and so young, and row 5 is the block-id backfill's, whose transaction began before
// the write and committed above it, so it is old. The fold stops below the agent's rows.
func backfillRowAboveYoungRows(t *testing.T) {
	t.Helper()
	database, versioned, artifactID := newTailRuleDocument(t)
	ageUpdateVersions(t, database, artifactID, time.Hour, 1, 2, 5)
	before, cursor := storedRows(t, database, artifactID), settlementCursor(t, database, artifactID)
	reading := storedReading(t, versioned, artifactID)

	result := compactUnderTail(t, versioned, artifactID)
	standing := rowVersions(storedRows(t, database, artifactID))
	if !slices.Contains(standing, 3) || !slices.Contains(standing, 4) {
		t.Fatalf("the compaction left rows %v: the backfill's old row 5 carried the fold through the agent's young rows 3 and 4", standing)
	}
	if result.outcome != compactCompacted || result.deleted != 1 {
		t.Fatalf("the compaction = %+v, want row 1 folded into the fold point 2 and deleted", result)
	}
	requireCompactedFrom(t, database, artifactID, before, 2, cursor)
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
	}
}

// everyRowOld is the row the rule answers as the base does: with no young row to cap it, the fold
// point is the newest row and the whole log folds into it.
func everyRowOld(t *testing.T) {
	t.Helper()
	database, versioned, artifactID := newTailRuleDocument(t)
	ageUpdateVersions(t, database, artifactID, time.Hour, 1, 2, 3, 4, 5)
	before, cursor := storedRows(t, database, artifactID), settlementCursor(t, database, artifactID)
	reading := storedReading(t, versioned, artifactID)

	result := compactUnderTail(t, versioned, artifactID)
	if result.outcome != compactCompacted || result.deleted != 4 {
		t.Fatalf("the compaction = %+v, want the whole log folded into row 5", result)
	}
	requireCompactedFrom(t, database, artifactID, before, 5, cursor)
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
	}
}

// newTailRuleDocument is a document of five stored rows, every one young, on a PgVersioned no
// service shares, with its settlement cursor at row 2 as newHeldCompactionDocument's rows are
// read.
func newTailRuleDocument(t *testing.T) (*store.Store, *PgVersioned, string) {
	t.Helper()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "one")
	writer := newProofHistory(t, 101)
	appendUpdates(t, versioned, artifactID,
		writer.write("one\n"), writer.write("one\n\ntwo\n"), writer.write("three\n"),
		writer.write("three\n\nfour\n"), writer.write("five\n"))
	setSettlementCursor(t, database, artifactID, 2)
	return database, versioned, artifactID
}

// ageUpdateVersions makes the document's rows of exactly these versions age old before the
// database's clock, leaving every other row as it was written: the two transactions' shape, where
// a row's age is its own transaction's and not its version's.
func ageUpdateVersions(t *testing.T, database *store.Store, artifactID string, age time.Duration, versions ...int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update doc_updates set created_at = now() - make_interval(secs => $3)
		where artifact_id = $1 and version = any($2)
	`, artifactID, versions, age.Seconds()); err != nil {
		t.Fatalf("age the document's updates %v: %v", versions, err)
	}
}
