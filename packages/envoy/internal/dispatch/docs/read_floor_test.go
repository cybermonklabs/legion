package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listVersion and belowList are, in the rows of the read floor, the read version of a content
// shape a document holds and the version of a page below it.
const listVersion, belowList = 19, 18

// historyWriters is every method of VersionedStore that stores to a document's history, with what
// it stores. A document whose history takes a content shape needs its read floor stored first, so
// each caller of these methods, in internal/dispatch and cmd, says whether it writes that floor or
// why it needs none (floorwriters.Callers, internal/lint/floorwriters, whose list of the writers
// this table's keys must equal).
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
	t.Run("the document's last list deleted", func(t *testing.T) {
		t.Parallel()
		s, room, _, _ := gateRoom(t, listSeed, slog.LevelWarn, nil)
		// The list's introduction stored the floor, as a creator build's write does.
		if err := s.persistence.RaiseReadFloor(context.Background(), room, listVersion); err != nil {
			t.Fatal(err)
		}
		if _, err := joinedReplaceText(s, room, pageCheckSeed, classifiedAgent); err != nil {
			t.Fatalf("replace the text with one that holds no list: %v", err)
		}
		if text, err := s.Text(context.Background(), room); err != nil || strings.Contains(text, "- Listed.") {
			t.Fatalf("the document reads %q (%v) after the replacement, want no list", text, err)
		}
		requireReadFloor(t, s.persistence, room, listVersion, "once the document's last list is deleted")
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

// floorAtTheListsNote sets s's commit note hook, until t ends, to read room's stored read floor in
// the note of the first commit after which the resident room holds a requirement's widened shape,
// under the document's lock, before ygo logs that commit; it returns the floor that note read, -1
// before it ran.
func floorAtTheListsNote(t *testing.T, s *Service, room string) func() int {
	t.Helper()
	rendering := roomRenderingOf(t, s, room)
	var floor atomic.Int64
	floor.Store(-1)
	s.OnCommitNoteForTest(func(noted string, _ []byte) {
		if noted != room || floor.Load() != -1 || !rendering.holdsShape(widenedShape("requirement")) {
			return
		}
		read, err := s.persistence.ReadFloor(context.Background(), room)
		if err != nil {
			read = -2
		}
		floor.Store(int64(read))
	})
	testcleanup.Add(t, func() { s.OnCommitNoteForTest(nil) })
	return func() int { return int(floor.Load()) }
}

// requireStoredWithItsFloor fails t unless room's stored history on s holds a list and its stored
// read floor is listVersion: the update and its floor, committed together.
func requireStoredWithItsFloor(t *testing.T, s *Service, room string, holds bool) {
	t.Helper()
	loaded, err := s.persistence.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	if stored := findElement(copyPageDocument(t, loaded.Update, 846).GetXmlFragment(fragmentName), "bullet_list") != nil; stored != holds {
		t.Fatalf("the stored history holds a list %t, want %t", stored, holds)
	}
	want := 0
	if holds {
		want = listVersion
	}
	requireReadFloor(t, s.persistence, room, want, "beside the stored history")
}

// Every writer that can introduce a content shape stores the document's read floor before the
// write that introduces it commits. A page's frame and a guarded landing store it in the page apply
// check, so the commit note of the commit that introduced the list finds it stored. A server write
// stores it in its own transaction, so the stored history holds the list and the floor together:
// the edits route's insert, by a splice and by InsertAt for a reading, a retype, SetBlockBody
// through applyLive, a suggestion's accept whose wording splits the marked paragraph, a replacement
// of the whole text (the upload into an existing document), an upload into an existing document
// whose live state passes the decode cap, which rebuilds its history from the upload's tree, a new
// document's seed (the upload or import that makes its document, and an issue created with text,
// call SeedText) and a rebuild from supplied markdown; a server write whose transaction rolls back
// leaves neither. An edit of a document that holds no shape stores no floor.
func TestEveryIntroductionOfAContentShapeStoresTheFloorFirst(t *testing.T) {
	// Not parallel: the writers create the list (stageCreation), which is the whole process's.
	stageCreation(t)
	t.Run("a page frame", func(t *testing.T) {
		s, room, serverURL, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		seen := floorAtTheListsNote(t, s, room)
		p.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed by a page.")(t, p.doc)))
		p.readUntil("the room's answer to the page's list", func() bool { return len(p.statuses) == 3 })
		if p.statuses[2] != 1 {
			t.Fatalf("the page's list was answered %v", p.statuses)
		}
		if floor := seen(); floor != listVersion {
			t.Fatalf("the note of the commit that introduced the list read the floor %d, want %d, stored before the commit", floor, listVersion)
		}
		requireReadFloor(t, s.persistence, room, listVersion, "after the page's list")
	})
	t.Run("a guarded landing", func(t *testing.T) {
		s, room, serverURL, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		seen := floorAtTheListsNote(t, s, room)
		// P, another client's, adds a requirement first in the document, and U, written after P,
		// puts a list into it: U parks until P arrives, and its guarded landing introduces the list.
		writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(p.doc, nil), 844)
		fragment := writer.GetXmlFragment(fragmentName)
		requirement, paragraph, run := crdt.NewYXmlElement("requirement"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		predecessor := docspeer.Transact(writer, func(tx *crdt.Transaction) {
			fragment.InsertElement(tx, 0, requirement)
			requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "parked-requirement")
			requirement.InsertElement(tx, 0, paragraph)
			paragraph.InsertText(tx, 0, run)
			run.Insert(tx, 0, "Parked.", nil)
		})
		parked := listInto("requirement", "Listed in the parked requirement.")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 845))
		p.sendSync(ygsync.EncodeUpdate(parked))
		p.readUntil("the room's answer to the parked list", func() bool { return len(p.statuses) == 3 })
		if p.statuses[2] != 1 || s.srv.GetDoc(room).PendingStats().Guarded == 0 {
			t.Fatalf("the list into a requirement the room lacks was answered %v and parks nothing", p.statuses)
		}
		if floor := seen(); floor != -1 {
			t.Fatalf("the room held the list before its predecessor arrived (its note read the floor %d)", floor)
		}
		p.sendSync(ygsync.EncodeUpdate(predecessor))
		p.readUntil("the room's answer to the predecessor", func() bool { return len(p.statuses) == 4 })
		if p.statuses[3] != 1 || !pageHolds(t, s.srv.GetDoc(room), parked) {
			t.Fatalf("the predecessor was answered %v, and the room holds the parked list %t", p.statuses, pageHolds(t, s.srv.GetDoc(room), parked))
		}
		if floor := seen(); floor != listVersion {
			t.Fatalf("the note of the guarded landing that introduced the list read the floor %d, want %d, stored before the landing", floor, listVersion)
		}
	})
	for _, row := range []struct {
		name, seed string
		write      func(ctx context.Context, s *Service, room string) error
	}{
		{name: "the edits route's insert", seed: pageCheckSeed, write: func(ctx context.Context, s *Service, room string) error {
			_, err := s.ApplyOps(ctx, room, []model.EditOp{{Op: "insert", Into: "block:requirement", Markdown: "- Listed by the edits route."}}, classifiedAgent, nil)
			return err
		}},
		{name: "the edits route's insert of a reading that holds a list", seed: "Earlier.\n\n::::decision{#d1}\nWe chose Friday.\n::::\n", write: func(ctx context.Context, s *Service, room string) error {
			_, err := s.ApplyOps(ctx, room, []model.EditOp{{Op: "insert", Into: "block:d1", Markdown: ":::reading{#r1}\nThe agent reads it as Friday.\n\n- Listed in the reading.\n:::"}}, classifiedAgent, nil)
			return err
		}},
		{name: "a retype", seed: "Earlier.\n\n:::callout{#c1}\nNoted.\n\n- Listed in the callout.\n:::\n", write: func(ctx context.Context, s *Service, room string) error {
			_, err := s.ApplyOps(ctx, room, []model.EditOp{{Op: "retype", Block: "c1", Type: "requirement"}}, classifiedAgent, nil)
			return err
		}},
		{name: "SetBlockBody through applyLive", seed: pageCheckSeed, write: func(ctx context.Context, s *Service, room string) error {
			body, err := pmdoc.Parse("Required.\n\n- Listed by SetBlockBody.\n")
			if err != nil {
				return err
			}
			return s.applyLive(ctx, room, classifiedAgent, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
				start, err := startTree(current, doc)
				if err != nil {
					return err
				}
				next, err := pmdoc.SetBlockBody(start.Node(), "requirement", body.Children, nil)
				if err != nil {
					return err
				}
				fragment := doc.GetXmlFragment(fragmentName)
				var updateErr error
				transact(func(tx *crdt.Transaction) { updateErr = pmdoc.Update(tx, fragment, next) })
				return updateErr
			})
		}},
		{name: "a replacement of the whole text", seed: pageCheckSeed, write: func(ctx context.Context, s *Service, room string) error {
			precondition, err := replacementPrecondition(ctx, s, room)
			if err != nil {
				return err
			}
			_, err = s.ReplaceText(ctx, room, listSeed, classifiedAgent, precondition)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, _, _ := gateRoom(t, row.seed, slog.LevelWarn, nil)
			if err := joinedWrite(s, func(ctx context.Context) error { return row.write(ctx, s, room) }); err != nil {
				t.Fatalf("the write: %v", err)
			}
			requireStoredWithItsFloor(t, s, room, true)
		})
	}
	t.Run("an upload whose live state passes the decode cap", func(t *testing.T) {
		database := storetest.Open(t)
		room := createDocument(t, database, pageCheckSeed)
		// The stored history stands one item under the decode cap, as the items many versions
		// deleted leave it: the document's tree, and in its first paragraph's text a run of single
		// characters, each written at the text's start so that no two merge, all deleted again.
		// The upload's own items take its live state past the cap, so its history is rebuilt from
		// the upload's tree, which holds the list the stored history does not (rebuildUpload).
		const margin = 1
		writer := crdt.New(crdt.WithClientID(7))
		fragment := writer.GetXmlFragment(fragmentName)
		seeded, err := pmdoc.ParseForWrite(pageCheckSeed, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.TransactE(func(tx *crdt.Transaction) error { return pmdoc.Update(tx, fragment, seeded) }); err != nil {
			t.Fatal(err)
		}
		text := firstPageText(t, elementOfType(t, fragment, "paragraph"))
		deleted := maxUpdateItems - margin - writer.StructCount()
		writer.Transact(func(tx *crdt.Transaction) {
			for range deleted {
				text.Insert(tx, 0, "x", nil)
			}
		})
		writer.Transact(func(tx *crdt.Transaction) { text.Delete(tx, 0, deleted) })
		if count := writer.StructCount(); count != maxUpdateItems-margin {
			t.Fatalf("the stored history holds %d items, want %d, %d under the decode cap", count, maxUpdateItems-margin, margin)
		}
		stored := crdt.EncodeStateAsUpdateV1(writer, nil)
		appendUpdates(t, NewPgVersioned(database), room, stored)
		s := newTestServiceOn(t, database)
		s.settle = time.Hour
		// joinedReplaceText reads the token outside the write, so the write's fork reads cold, as
		// the rebuild requires: no room of the document is open.
		if _, err := joinedReplaceText(s, room, listSeed, classifiedAgent); err != nil {
			t.Fatalf("upload the list past the decode cap: %v", err)
		}
		if history := historyCountOf(t, s, room); history.rows != 1 {
			t.Fatalf("the stored history holds %d updates after the upload, want the one its rebuild seeded", history.rows)
		}
		requireStoredWithItsFloor(t, s, room, true)
	})
	t.Run("a suggestion's accept", func(t *testing.T) {
		s, room, _, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		if _, err := joinedMarkQuote(s, room, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: classifiedAgent}, "Required.", nil); err != nil {
			t.Fatalf("mark the suggestion: %v", err)
		}
		if err := joinedAcceptSuggestion(s, room, "s1", "Required.\n\n- Listed by an accepted suggestion.", classifiedAlice); err != nil {
			t.Fatalf("accept the suggestion: %v", err)
		}
		requireStoredWithItsFloor(t, s, room, true)
	})
	t.Run("a rebuild from supplied markdown", func(t *testing.T) {
		s, room, _, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		// A rebuild takes only a document whose stored history cannot load: one update that does
		// not decode, stored past the head as a corrupt row is (the store's append refuses it).
		if _, err := s.store.Pool.Exec(context.Background(), `
			insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, '\xff'::bytea, true)`,
			room, storedHead(t, s.store, room)+1); err != nil {
			t.Fatalf("store an undecodable update: %v", err)
		}
		markdown := listSeed
		if err := joinedWrite(s, func(ctx context.Context) error {
			_, _, err := s.RebuildDocument(ctx, room, &markdown, classifiedAgent)
			return err
		}); err != nil {
			t.Fatalf("rebuild the document from markdown: %v", err)
		}
		requireStoredWithItsFloor(t, s, room, true)
	})
	t.Run("a new document's seed", func(t *testing.T) {
		database := storetest.Open(t)
		room := createDocument(t, database, "Earlier.")
		s := newTestServiceOn(t, database)
		seedServiceText(t, s, room, listSeed)
		requireStoredWithItsFloor(t, s, room, true)
	})
	t.Run("a server write whose transaction rolls back", func(t *testing.T) {
		s, room, _, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		rolledBack := errors.New("the write's caller fails after the insert")
		if err := joinedWrite(s, func(ctx context.Context) error {
			if _, err := s.ApplyOps(ctx, room, []model.EditOp{{Op: "insert", Into: "block:requirement", Markdown: "- Listed, then rolled back."}}, classifiedAgent, nil); err != nil {
				return err
			}
			return rolledBack
		}); !errors.Is(err, rolledBack) {
			t.Fatalf("the write answered %v, want its caller's failure", err)
		}
		requireStoredWithItsFloor(t, s, room, false)
	})
	t.Run("an edit of a document that holds no shape", func(t *testing.T) {
		s, room, _, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		if _, err := joinedApplyOps(s, room, []model.EditOp{{Op: "replace", Find: "Required.", With: "Required, edited."}}, classifiedAgent, nil); err != nil {
			t.Fatalf("the edit: %v", err)
		}
		requireStoredWithItsFloor(t, s, room, false)
	})
}

// A page below the document's stored read floor is refused on every process, also on one whose
// room has not yet received the content shape that raised the floor. The first of two services on
// one database takes a list from a page of this release, which this process creates, with its
// store of that update held, so the second's room, resident in one subtest and loaded from the
// store at the connect in the other, holds no list. A page at 18 connecting to the second service,
// whose sync carries a deletion of the requirement, is closed with DOC_NEWER_CONTENT before any
// message, and nothing it sends reaches a room or a stored row; a page at 19 is admitted. Once the
// hold is released, the store and each service hold the requirement, its text and its list.
func TestTheStoredReadFloorRefusesAStalePageOnALaggingRoom(t *testing.T) {
	// Not parallel: the first service's page creates the list (stageCreation), which is the whole
	// process's.
	for _, resident := range []bool{true, false} {
		name := "a room loaded at the connect"
		if resident {
			name = "a resident room"
		}
		t.Run(name, func(t *testing.T) {
			stageCreation(t)
			ctx := context.Background()
			database := storetest.Open(t)
			room := createDocument(t, database, pageCheckSeed)
			tree, err := pmdoc.Parse(pageCheckSeed)
			if err != nil {
				t.Fatal(err)
			}
			seed, err := encodeDocumentTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			appendUpdates(t, NewPgVersioned(database), room, seed)
			first, firstServer := newHeldAppendsService(t, database)
			second, secondServer := newHeldAppendsService(t, database)
			if resident {
				if err := second.warmLiveDocument(ctx, room); err != nil {
					t.Fatalf("load the second service's room: %v", err)
				}
			}
			writer := dialPageAt(t, firstServer.URL, room, listVersion, true)
			requireAdmitted(t, writer, true)
			waitForLandedAppends(t, first, room)
			if err := first.HoldRoomPersistence(room, 10*time.Minute); err != nil {
				t.Fatalf("hold the first service's appends: %v", err)
			}
			testcleanup.Add(t, func() { _ = first.ReleaseRoomPersistence(room) })
			list := listInto("requirement", "Listed on the first service.")(t, writer.doc)
			writer.sendSync(ygsync.EncodeUpdate(list))
			// The room answers the frame only once its store of it lands, which the hold keeps, so
			// the row waits for the room to take the list instead.
			testwait.Until(t, "the first service's room to take the list", func() (bool, bool) {
				holds := pageHolds(t, first.srv.GetDoc(room), list)
				return holds, holds
			})
			requireReadFloor(t, first.persistence, room, listVersion, "once the first service's page introduced the list")
			if resident {
				if findElement(copyPageDocument(t, crdt.EncodeStateAsUpdateV1(second.srv.GetDoc(room), nil), 848).GetXmlFragment(fragmentName), "bullet_list") != nil {
					t.Fatal("the second service's room holds the list before the hold is released, so it does not lag")
				}
			} else {
				loaded, err := second.persistence.Load(ctx, room)
				if err != nil {
					t.Fatal(err)
				}
				if second.srv.GetDoc(room) != nil || findElement(copyPageDocument(t, loaded.Update, 849).GetXmlFragment(fragmentName), "bullet_list") != nil {
					t.Fatal("the second service's room is resident or its store holds the list before the hold is released, so a load at the connect does not lag")
				}
			}
			deleter := copyPageDocument(t, seed, 850)
			fragment := deleter.GetXmlFragment(fragmentName)
			requirement := elementOfType(t, fragment, "requirement")
			at := -1
			for index, node := range fragment.Children() {
				if node == requirement {
					at = index
				}
			}
			deletion := docspeer.Transact(deleter, func(tx *crdt.Transaction) { fragment.Delete(tx, at, 1) })
			stale := dialStatusFramePage(t, secondServer.URL, room, page(belowList, min(belowList, pmdoc.SchemaCreatable())))
			stale.doc = deleter
			// The page sends its token and the deletion as a provider of a page that made it offline
			// does once its socket opens; a write that fails because the socket has ended is that end.
			_ = stale.connection.WriteMessage(gws.BinaryMessage, hocuspocusTokenMessage(room, strconv.Itoa(belowList)))
			_ = stale.connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(room, ygsync.EncodeUpdate(deletion)))
			requireNeverServed(t, stale, contracts.DocumentNewerContentCloseCode, contracts.DocumentNewerContentCloseReason, "a page at 18 on the lagging service")
			requireAdmitted(t, dialPageAt(t, secondServer.URL, room, listVersion, true), true)
			if err := first.ReleaseRoomPersistence(room); err != nil {
				t.Fatal(err)
			}
			waitForLandedAppends(t, first, room)
			loaded, err := first.persistence.Load(ctx, room)
			if err != nil {
				t.Fatal(err)
			}
			requireRequirementWithItsList(t, "the stored history once the hold is released", copyPageDocument(t, loaded.Update, 851))
			for _, service := range []*Service{first, second} {
				text, err := service.Text(ctx, room)
				if err != nil || !strings.Contains(text, ":::requirement") || !strings.Contains(text, "Required.") || !strings.Contains(text, "- Listed on the first service.") {
					t.Fatalf("a service reads the document as %q (%v), want the requirement, its text and its list", text, err)
				}
			}
		})
	}
}

// floorStore is a store whose read floor's writes and reads a row fails, holds or counts:
// RaiseReadFloor fails with raiseErr, or, while hold is set, waits for its context's end after it
// says so on entered; RaiseReadFloorTx fails with raiseTxErr; ReadFloor fails with readErr; and
// floorCalls counts every call of the three.
type floorStore struct {
	VersionedStore
	raiseErr, raiseTxErr, readErr atomic.Pointer[error]
	hold                          atomic.Bool
	entered                       chan struct{}
	floorCalls                    atomic.Int64
}

func (s *floorStore) RaiseReadFloor(ctx context.Context, room string, version int) error {
	s.floorCalls.Add(1)
	if err := s.raiseErr.Load(); err != nil {
		return *err
	}
	if s.hold.Load() {
		s.entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	return s.VersionedStore.RaiseReadFloor(ctx, room, version)
}

func (s *floorStore) RaiseReadFloorTx(ctx context.Context, tx pgx.Tx, room string, version int) error {
	s.floorCalls.Add(1)
	if err := s.raiseTxErr.Load(); err != nil {
		return *err
	}
	return s.VersionedStore.RaiseReadFloorTx(ctx, tx, room, version)
}

func (s *floorStore) ReadFloor(ctx context.Context, room string) (int, error) {
	s.floorCalls.Add(1)
	if err := s.readErr.Load(); err != nil {
		return 0, *err
	}
	return s.VersionedStore.ReadFloor(ctx, room)
}

// floorStoreRoom is a document holding pageCheckSeed, stored with no read floor, served over HTTP by
// a service of its own whose store is a floorStore and whose clock is fake, with the test hooks
// on and its settlement an hour away; logs holds its lines at WARN and above.
func floorStoreRoom(t *testing.T) (s *Service, store *floorStore, fake *clocktest.Fake, room, serverURL string, logs *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	room = createDocument(t, database, pageCheckSeed)
	tree, err := pmdoc.Parse(pageCheckSeed)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, NewPgVersioned(database), room, seed)
	store = &floorStore{VersionedStore: NewPgVersioned(database), entered: make(chan struct{}, 1)}
	fake = clocktest.Held()
	deps := testServiceDeps(database)
	deps.Persistence, deps.Clock, deps.Logger, deps.TestHooks, deps.Settle = store, fake, logger, true, time.Hour
	s = New(deps)
	testcleanup.Add(t, func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return s, store, fake, room, newTestServer(t, s).URL, logs
}

// requireNoList fails t unless neither room's resident document on s nor its stored history holds
// a list, nor other's copy of the document.
func requireNoList(t *testing.T, s *Service, room string, other *statusFramePage) {
	t.Helper()
	loaded, err := s.persistence.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range []struct {
		name string
		doc  *crdt.Doc
	}{
		{"the room", copyPageDocument(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), 852)},
		{"the stored history", copyPageDocument(t, loaded.Update, 853)},
		{"the other page", other.doc},
	} {
		if findElement(held.doc.GetXmlFragment(fragmentName), "bullet_list") != nil {
			t.Fatalf("%s holds the list whose floor was not stored", held.name)
		}
	}
}

// A frame that introduces a content shape whose read floor the store does not take has no effect:
// the page is closed with the transient DOC_BUSY and the line naming it, and the room, the stored
// history and the other pages show nothing of it; the same page, reconnected with the frame in its
// sync, applies it once the store takes the floor, floor first. A floor write that does not finish
// within readFloorWriteTimeout closes the page the same way and lets go of the room's lock. A
// guarded landing whose floor write fails keeps its structs guarded and lands, floor first, at the
// room's next load. A server write whose floor write fails rolls back with its update, an edit and
// a new document's seed alike. A floor that cannot be read refuses the socket 503 before any
// message. And the page apply check's floor write runs on the rooms pool.
func TestAFloorWriteThatFailsRefusesTheIntroduction(t *testing.T) {
	// Not parallel: the pages and writes create the list (stageCreation), which is the whole
	// process's.
	stageCreation(t)
	ctx := context.Background()
	storeDown := errors.New("the read floor's store is down")
	t.Run("a page's frame", func(t *testing.T) {
		s, store, _, room, serverURL, logs := floorStoreRoom(t)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		other := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, other, true)
		store.raiseErr.Store(&storeDown)
		p.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed while the floor's store is down.")(t, p.doc)))
		if answered := p.barrier("the page's barrier after its list"); answered || !closedWith(p, contracts.DocumentBusyCloseCode, contracts.DocumentBusyCloseReason) {
			t.Errorf("the page whose list's floor was not stored was answered %t and ended with %v, want it closed with %d", answered, p.ended, contracts.DocumentBusyCloseCode)
		}
		requireAdmitted(t, other, true)
		waitForLandedAppends(t, s, room)
		requireNoList(t, s, room, other)
		const line = "dispatch: close a page whose update introduces content before its document's read floor could be stored"
		if lines := logs.Lines(line); strings.Count(lines, line) != 1 || !strings.Contains(lines, "room="+room) ||
			!strings.Contains(lines, fmt.Sprintf("since=%d", listVersion)) || !strings.Contains(lines, storeDown.Error()) {
			t.Fatalf("the close logged:\n%s", lines)
		}
		store.raiseErr.Store(nil)
		seen := floorAtTheListsNote(t, s, room)
		again := dialStatusFramePage(t, serverURL, room, page(listVersion, min(listVersion, pmdoc.SchemaCreatable())))
		again.doc = p.doc
		again.send(hocuspocusTokenMessage(room, strconv.Itoa(listVersion)))
		again.readUntil("the room's answer to the reconnect's token", func() bool { return again.tokenAnswers == 1 })
		again.handshake()
		if again.statuses[0] != 1 {
			t.Fatalf("the reconnect's sync carrying the list was answered %v", again.statuses)
		}
		if floor := seen(); floor != listVersion {
			t.Fatalf("the note of the commit that introduced the list read the floor %d, want %d, stored before the commit", floor, listVersion)
		}
	})
	t.Run("a floor write past its bound", func(t *testing.T) {
		s, store, fake, room, serverURL, _ := floorStoreRoom(t)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		other := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, other, true)
		store.hold.Store(true)
		p.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed while the floor's write hangs.")(t, p.doc)))
		testwait.Receive(t, "the page apply check's floor write", store.entered)
		fake.Advance(readFloorWriteTimeout)
		if answered := p.barrier("the page's barrier after its list"); answered || !closedWith(p, contracts.DocumentBusyCloseCode, contracts.DocumentBusyCloseReason) {
			t.Errorf("the page whose list's floor write hung was answered %t and ended with %v, want it closed with %d", answered, p.ended, contracts.DocumentBusyCloseCode)
		}
		// The other page's barrier is a commit of the room's, which takes the lock the hung floor
		// write's check held.
		requireAdmitted(t, other, true)
		requireNoList(t, s, room, other)
	})
	t.Run("a guarded landing", func(t *testing.T) {
		s, store, _, room, serverURL, _ := floorStoreRoom(t)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(p.doc, nil), 854)
		fragment := writer.GetXmlFragment(fragmentName)
		requirement, paragraph, run := crdt.NewYXmlElement("requirement"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		predecessor := docspeer.Transact(writer, func(tx *crdt.Transaction) {
			fragment.InsertElement(tx, 0, requirement)
			requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "parked-requirement")
			requirement.InsertElement(tx, 0, paragraph)
			paragraph.InsertText(tx, 0, run)
			run.Insert(tx, 0, "Parked.", nil)
		})
		parked := listInto("requirement", "Listed in the parked requirement.")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 855))
		store.raiseErr.Store(&storeDown)
		p.sendSync(ygsync.EncodeUpdate(parked))
		p.sendSync(ygsync.EncodeUpdate(predecessor))
		p.readUntil("the room's answers to the parked list and its predecessor", func() bool { return len(p.statuses) == 4 })
		if p.statuses[2] != 1 || p.statuses[3] != 1 {
			t.Fatalf("the parked list and its predecessor were answered %v", p.statuses)
		}
		live := s.srv.GetDoc(room)
		if pageHolds(t, live, parked) || live.PendingStats().Guarded == 0 {
			t.Fatalf("the room holds the list whose floor was not stored (%t), or keeps none of it guarded (%d)", pageHolds(t, live, parked), live.PendingStats().Guarded)
		}
		waitForLandedAppends(t, s, room)
		store.raiseErr.Store(nil)
		_ = p.connection.Close()
		if err := s.Evict(ctx, room); err != nil {
			t.Fatal(err)
		}
		waitForNoLiveDocument(t, s, room)
		var floors []int
		var mu sync.Mutex
		s.OnCommitNoteForTest(func(noted string, _ []byte) {
			if noted != room {
				return
			}
			floor, err := s.persistence.ReadFloor(context.Background(), room)
			if err != nil {
				floor = -2
			}
			mu.Lock()
			floors = append(floors, floor)
			mu.Unlock()
		})
		testcleanup.Add(t, func() { s.OnCommitNoteForTest(nil) })
		if err := s.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("load the room again: %v", err)
		}
		if !pageHolds(t, s.srv.GetDoc(room), parked) {
			t.Fatal("the room's next load did not land the guarded list once the floor's store took it")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(floors) == 0 || floors[len(floors)-1] != listVersion {
			t.Fatalf("the notes of the load's landing read the floors %v, want the last at %d, stored before the landing", floors, listVersion)
		}
	})
	t.Run("a server write", func(t *testing.T) {
		s, store, _, room, _, _ := floorStoreRoom(t)
		store.raiseTxErr.Store(&storeDown)
		if _, err := joinedApplyOps(s, room, []model.EditOp{{Op: "insert", Into: "block:requirement", Markdown: "- Listed while the floor's store is down."}}, classifiedAgent, nil); !errors.Is(err, storeDown) {
			t.Fatalf("the edits route's insert answered %v, want the floor's failure", err)
		}
		requireStoredWithItsFloor(t, s, room, false)
		fresh := createDocument(t, s.store, "Earlier.")
		if err := joinedWrite(s, func(ctx context.Context) error {
			_, err := s.SeedText(ctx, fresh, listSeed, classifiedAgent)
			return err
		}); !errors.Is(err, storeDown) {
			t.Fatalf("the seed answered %v, want the floor's failure", err)
		}
		if rows := storedRows(t, s.store, fresh); len(rows) != 0 {
			t.Fatalf("the refused seed stored %d rows", len(rows))
		}
		requireReadFloor(t, s.persistence, fresh, 0, "of the refused seed")
	})
	t.Run("a floor that cannot be read", func(t *testing.T) {
		_, store, _, room, serverURL, _ := floorStoreRoom(t)
		store.readErr.Store(&storeDown)
		connection, response, err := dialPage(t, serverURL, room, page(listVersion, min(listVersion, pmdoc.SchemaCreatable())))
		if err == nil {
			_ = connection.Close()
		}
		if response == nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("a page connecting while the floor cannot be read got %#v (%v), want 503 before the upgrade", response, err)
		}
	})
	t.Run("on the rooms pool", func(t *testing.T) {
		s, room, serverURL, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		holder, err := s.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
		// The holder's own row of the document's floor, uncommitted, holds the check's upsert of it.
		if _, err := holder.Exec(ctx, `insert into document_read_floors (artifact_id, read_version) values ($1, 1)`, room); err != nil {
			t.Fatal(err)
		}
		p.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed while the floor's row is held.")(t, p.doc)))
		application := testwait.Until(t, "the check's floor write to wait on the held row", func() (string, bool) {
			var name string
			err := s.store.Pool.QueryRow(ctx, `
				select application_name from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and query like '%document_read_floors%'`).Scan(&name)
			return name, err == nil
		})
		if application != "dispatch-rooms" {
			t.Errorf("the check's floor write runs on a connection named %q, want the rooms pool's dispatch-rooms", application)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		p.readUntil("the room's answer to the list", func() bool { return len(p.statuses) == 3 })
		if p.statuses[2] != 1 {
			t.Fatalf("the list was answered %v once the row was let go", p.statuses)
		}
		requireReadFloor(t, s.persistence, room, listVersion, "once the held row was let go")
	})
	t.Run("a settlement's landing while the shared pool is held", func(t *testing.T) {
		s, room, serverURL, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		// P, another process's, adds a requirement, which reaches this room only through the
		// store; U, the page's, puts a list into it and parks until a catch-up brings P.
		writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(p.doc, nil), 860)
		fragment := writer.GetXmlFragment(fragmentName)
		requirement, paragraph, run := crdt.NewYXmlElement("requirement"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		predecessor := docspeer.Transact(writer, func(tx *crdt.Transaction) {
			fragment.InsertElement(tx, 0, requirement)
			requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "parked-requirement")
			requirement.InsertElement(tx, 0, paragraph)
			paragraph.InsertText(tx, 0, run)
			run.Insert(tx, 0, "Parked.", nil)
		})
		parked := listInto("requirement", "Listed in the parked requirement.")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 861))
		p.sendSync(ygsync.EncodeUpdate(parked))
		p.readUntil("the room's answer to the parked list", func() bool { return len(p.statuses) == 3 })
		live := s.srv.GetDoc(room)
		if p.statuses[2] != 1 || live.PendingStats().Guarded == 0 {
			t.Fatalf("the list into a requirement the room lacks was answered %v and parks nothing", p.statuses)
		}
		waitForLandedAppends(t, s, room)
		appendUpdates(t, NewPgVersioned(s.store), room, predecessor)
		settlement, err := s.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = settlement.Rollback(ctx) })
		// Every other connection of the shared pool is held until the settlement returns, so a
		// floor write that took one would wait out its bound and leave the list guarded.
		var held []*pgxpool.Conn
		release := func() {
			for _, conn := range held {
				conn.Release()
			}
			held = nil
		}
		testcleanup.Add(t, release)
		giveUp := testwait.Context(t)
		for range int(s.store.Pool.Config().MaxConns) - int(s.store.Pool.Stat().AcquiredConns()) {
			conn, err := s.store.Pool.Acquire(giveUp)
			if err != nil {
				t.Fatalf("hold the shared pool's connections: %v", err)
			}
			held = append(held, conn)
		}
		if _, err := s.catchUpRoom(ctx, settlement, room, live); err != nil {
			t.Fatalf("the settlement's catch-up: %v", err)
		}
		landed := pageHolds(t, live, parked)
		release()
		if !landed {
			t.Fatal("the settlement's catch-up did not land the guarded list while the shared pool was held: its floor write did not run on the rooms pool")
		}
		requireReadFloor(t, s.persistence, room, listVersion, "once the settlement's landing introduced the list")
	})
}
