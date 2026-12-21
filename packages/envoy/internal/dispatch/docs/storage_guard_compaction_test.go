package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A compaction of a floored document's old rows passes the storage guard: a store storetest
// opens declares every schema version, as a process of this release declares its own, so the
// fold's update of its head row and its delete of the rows below it are taken, every row folds
// into the head, and the document reads as it did, its floor kept.
//
// Negative control: a storetest store that declares no version has the compaction refused by the
// guard.
func TestACompactionOfAFlooredDocumentPassesTheGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, holdSeed)
	writer := newProofHistory(t, 101)
	appendUpdates(t, versioned, artifactID, writer.write(holdSeed), writer.write(holdWidened), writer.write(holdWidened+"\nLater.\n"))
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	widened, err := pmdoc.Parse(holdWidened)
	if err != nil {
		t.Fatal(err)
	}
	floor := pmdoc.ContentSince(widened)
	if floor == 0 {
		t.Fatalf("%q holds no widened content to floor the document with", holdWidened)
	}
	if err := versioned.RaiseReadFloor(ctx, artifactID, floor); err != nil {
		t.Fatalf("raise the document's read floor: %v", err)
	}
	before, reading := storedRows(t, database, artifactID), storedReading(t, versioned, artifactID)

	result, err := versioned.compactRoom(ctx, artifactID, tailRule, true)
	if err != nil || result.outcome != compactCompacted || result.deleted != len(before)-1 {
		t.Fatalf("the compaction of the floored document = %+v, %v; want its %d rows folded into one", result, err, len(before))
	}
	requireCompactedFrom(t, database, artifactID, before, before[len(before)-1].version, settlementCursor(t, database, artifactID))
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
	}
	requireReadFloor(t, versioned, artifactID, floor, "after the compaction")
}
