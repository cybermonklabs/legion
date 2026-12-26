package docs

import (
	"testing"

	"github.com/reearth/ygo/persistence"
)

// A settlement's read watch holds the version at which the last commit at or before the read's
// position was stored, whichever store stored it: a flush's room updates, before or after the
// watch was placed, and a repair stored between them. A store of a commit past the position marks
// it passed and moves no head, an ended watch is no longer the cursor's, and a read with no room
// instance has no watch.
func TestAReadWatchHoldsTheVersionItsReadsLastUpdateWasStoredAt(t *testing.T) {
	t.Parallel()
	cursor := &roomCursor{through: 10}
	stored := func(classes []uint64, versions []persistence.Version, repairSeqs []uint64, repairs []persistence.Version) {
		flush := &RoomFlush{cursor: cursor, versions: versions, credits: make([]*UpdateCredit, len(classes)), repairs: repairs, repairSeqs: repairSeqs}
		for _, seq := range classes {
			flush.classes = append(flush.classes, &queuedClass{documentUpdateClass: documentUpdateClass{seq: seq, durable: true, cursor: cursor}})
		}
		flush.markStored(nil)
	}
	read := cursor.watchRead()
	requireStored := func(when string, wantHead int64, wantPassed bool) {
		t.Helper()
		if head, passed := read.stored(); head != wantHead || passed != wantPassed {
			t.Fatalf("%s the watch holds head %d, passed %v; want %d, %v", when, head, passed, wantHead, wantPassed)
		}
	}

	stored([]uint64{1, 2}, []persistence.Version{11, 12}, nil, nil)
	read.place(3)
	requireStored("with the read's first two commits stored before it was placed,", 12, false)
	stored([]uint64{4}, []persistence.Version{14}, []uint64{3}, []persistence.Version{13})
	requireStored("with the read's repair and a later commit stored,", 13, true)
	stored([]uint64{5}, []persistence.Version{15}, nil, nil)
	requireStored("with another later commit stored,", 13, true)

	read.end()
	if len(cursor.reads) != 0 {
		t.Fatalf("the cursor keeps %d watches after the read's watch ended, want none", len(cursor.reads))
	}

	// A read of a document no room load listed has no cursor, and so no watch.
	var unlisted *roomCursor
	none := unlisted.watchRead()
	none.place(1)
	if head, passed := none.stored(); none != nil || head != -1 || passed {
		t.Fatalf("a read with no cursor watches %v, holding head %d, passed %v; want no watch", none, head, passed)
	}
	none.end()
}
