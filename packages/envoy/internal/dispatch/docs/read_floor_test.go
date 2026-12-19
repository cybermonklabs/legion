package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listVersion and belowList are, in the rows of the read floor, the read version of a content
// shape a document holds and the version of a page below it.
const listVersion, belowList = 19, 18

// historyWriters is every method of VersionedStore that stores to a document's history, with what
// it stores. A document whose history takes a content shape needs its read floor stored first, so
// each caller of these methods says whether it writes that floor or why it needs none
// (floorwriters.Callers, internal/lint/floorwriters, which reads this table's keys).
var historyWriters = map[string]string{
	"AppendRoomFlush":         "a room's batch of the browser updates its update observer classified, the room's own persistence",
	"AppendUpdatesWithCredit": "a room's updates it is handed, which the room's persistence stores for an update no class was recorded for",
	"AppendParkedUpdate":      "a room's parked bytes, which integrate only through a later commit of the room",
	"AppendGuardedUpdate":     "a page's guarded bytes, which land only through the page apply check",
	"AppendRoomUpdatesTx":     "a room's queued updates, inside a durable writer's transaction (flushThrough)",
	"AppendUpdateTx":          "a server write's update, inside the transaction it joined",
	"RebuildTx":               "one seed in place of the document's history, inside the rebuild's transaction",
	"AppendUpdate":            "ygo's append of one update, a batch of one of AppendUpdatesWithCredit",
	"PruneAfter":              "ygo's prune: the history cut back to a version, with the rolled-back state the room already held",
}

// historyReaders is every method of VersionedStore that reads a document's history or its read
// floor and stores nothing.
var historyReaders = map[string]string{
	"Load":            "ygo's load of a room, the stored history folded",
	"ListVersions":    "the stored updates' versions",
	"GetUpdate":       "one stored update",
	"MaterializeAt":   "the state the history folds to at a version",
	"RestoreSnapshot": "a named snapshot's state",
	"Head":            "the version Load folds up to now",
	"DocumentStamp":   "the stored state a read of the document meets now",
	"DocumentStamps":  "DocumentStamp of several documents, in one read-only batch of the rooms pool",
	"LoadDocument":    "the stored state decoded once, with the stamp it was read under",
	"ReadFloor":       "the document's read floor, which admission holds a page's version to",
}

// storeHousekeeping is every method of VersionedStore that changes what the store holds of a
// document without adding content to its history.
var storeHousekeeping = map[string]string{
	"CaptureSnapshot":  "a named snapshot of a state the room already holds, kept beside the history",
	"Compact":          "ygo's keep-N compaction, which folds stored rows and adds no content",
	"compactRoom":      "Dispatch's compaction under the tail rule, which folds stored rows and adds no content",
	"Delete":           "the document's stored history removed",
	"pgVersioned":      "the PgVersioned the store is or wraps, which stores nothing",
	"RaiseReadFloor":   "the read floor itself, raised by the page apply check on the rooms pool",
	"RaiseReadFloorTx": "the read floor itself, raised by a server write in its own transaction",
}

// Every method of VersionedStore, its embedded ygo persistence's and its unexported ones among
// them, is in exactly one table, with a reason: a writer of a document's history, whose callers
// the floorwriters register classifies, a reader, or housekeeping. A method added to the store
// later fails here until it says which, and a table entry no method has any more fails too.
func TestEveryDurableWriterOfADocumentDecidesItsFloor(t *testing.T) {
	t.Parallel()
	tables := []struct {
		name    string
		methods map[string]string
	}{
		{"historyWriters", historyWriters},
		{"historyReaders", historyReaders},
		{"storeHousekeeping", storeHousekeeping},
	}
	store := reflect.TypeFor[VersionedStore]()
	held := make(map[string]bool, store.NumMethod())
	for index := range store.NumMethod() {
		name := store.Method(index).Name
		held[name] = true
		var named []string
		for _, table := range tables {
			if _, listed := table.methods[name]; listed {
				named = append(named, table.name)
			}
		}
		switch len(named) {
		case 0:
			t.Errorf("VersionedStore's method %s is in no table: name it in historyWriters if it stores to a document's history, whose callers floorwriters.Callers then classifies, in historyReaders if it reads, or in storeHousekeeping, with the reason", name)
		case 1:
		default:
			t.Errorf("VersionedStore's method %s is in %s: a method is in one table", name, strings.Join(named, " and "))
		}
	}
	for _, table := range tables {
		for _, name := range slices.Sorted(maps.Keys(table.methods)) {
			if !held[name] {
				t.Errorf("%s names %s, which VersionedStore does not have: drop it", table.name, name)
			}
			if strings.TrimSpace(table.methods[name]) == "" {
				t.Errorf("%s names %s with no reason", table.name, name)
			}
		}
	}
}

// requireReadFloor fails unless store answers want as artifactID's read floor.
func requireReadFloor(t *testing.T, store VersionedStore, artifactID string, want int, when string) {
	t.Helper()
	floor, err := store.ReadFloor(context.Background(), artifactID)
	if err != nil || floor != want {
		t.Fatalf("the read floor %s is %d (%v), want %d", when, floor, err, want)
	}
}

// A document's read floor never falls: a raise below it leaves it where it stood, so a page below
// a content shape the document once held stays refused after the shape is gone. One store raises
// it to below a list's version, to the list's and then below it again; and a raise from a second
// service, queued behind the first's transaction that raises it to the list's version, lands after
// that transaction's commit and leaves the greater.
func TestTheReadFloorNeverFalls(t *testing.T) {
	t.Parallel()
	t.Run("one store", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "before")
		versioned := NewPgVersioned(database)
		for _, step := range []struct{ raise, want int }{{belowList, belowList}, {listVersion, listVersion}, {belowList, listVersion}} {
			if err := versioned.RaiseReadFloor(context.Background(), artifactID, step.raise); err != nil {
				t.Fatalf("raise the read floor to %d: %v", step.raise, err)
			}
			requireReadFloor(t, versioned, artifactID, step.want, fmt.Sprintf("after a raise to %d", step.raise))
		}
	})
	t.Run("two services at once", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "before")
		first, second := newTestServiceOn(t, database), newTestServiceOn(t, database)
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the first service's write: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
		if err := first.persistence.RaiseReadFloorTx(ctx, tx, artifactID, listVersion); err != nil {
			t.Fatalf("raise the read floor in the first service's write: %v", err)
		}
		lower := make(chan error, 1)
		go func() { lower <- second.persistence.RaiseReadFloor(ctx, artifactID, belowList) }()
		testwait.Until(t, "the second service's raise to queue behind the first's write", func() (int, bool) {
			select {
			case err := <-lower:
				t.Fatalf("the second service's raise answered (%v) before it queued behind the first's write, so the two never ran at once", err)
			default:
			}
			waiting, err := storetest.LockWaiters(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			return waiting, waiting > 0
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the first service's write: %v", err)
		}
		if err := testwait.Receive(t, "the second service's raise", lower); err != nil {
			t.Fatalf("the second service's raise to %d: %v", belowList, err)
		}
		requireReadFloor(t, first.persistence, artifactID, listVersion, "after both raises")
		requireReadFloor(t, second.persistence, artifactID, listVersion, "read by the second service after both raises")
	})
}

// A document no write raised the floor of has none: ReadFloor answers 0, not an error.
func TestADocumentWithNoReadFloorReadsZero(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	requireReadFloor(t, NewPgVersioned(database), artifactID, 0, "of a document no write raised it for")
}

// storedFloorIn is the read floor tx reads of artifactID, and whether it holds a row.
func storedFloorIn(t *testing.T, tx pgx.Tx, artifactID string) (int, bool) {
	t.Helper()
	var floor int
	switch err := tx.QueryRow(context.Background(), `select read_version from document_read_floors where artifact_id = $1`, artifactID).Scan(&floor); {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, false
	case err != nil:
		t.Fatalf("read the read floor in the transaction: %v", err)
	}
	return floor, true
}

// A server write's raise of the floor commits or rolls back with the write: raised in a
// transaction that then rolls back, the floor is not stored.
func TestAReadFloorRaisedInATransactionGoesWithItsRollback(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	versioned := NewPgVersioned(database)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
	if err := versioned.RaiseReadFloorTx(ctx, tx, artifactID, listVersion); err != nil {
		t.Fatalf("raise the read floor in the write: %v", err)
	}
	if floor, stored := storedFloorIn(t, tx, artifactID); !stored || floor != listVersion {
		t.Fatalf("the write reads the read floor at %d (stored %t), want %d: the raise did not run in it, so its rollback tests nothing", floor, stored, listVersion)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	requireReadFloor(t, versioned, artifactID, 0, "after the write that raised it rolled back")
}

// In a transaction joined with Join, the floor's raise is queued on the transaction's write phase
// (write), as every write of a document operation is: the transaction holds the floor's row only
// through its batch and its commit, never while it forks or loads a room.
func TestAJoinedWritesReadFloorIsRaisedInItsWritePhase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := newTestServiceOn(t, database)
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	ctx, ledger := service.Join(context.Background(), tx)
	if err := service.persistence.RaiseReadFloorTx(ctx, tx, artifactID, listVersion); err != nil {
		t.Fatalf("raise the read floor in the joined write: %v", err)
	}
	if floor, stored := storedFloorIn(t, tx, artifactID); stored {
		t.Fatalf("the joined write reads the read floor at %d before its commit: the raise ran in its read phase, not its write phase", floor)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the joined write: %v", err)
	}
	requireReadFloor(t, service.persistence, artifactID, listVersion, "after the joined write committed")
}
