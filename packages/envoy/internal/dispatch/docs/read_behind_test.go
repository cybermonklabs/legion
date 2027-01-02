package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type behindReader struct {
	*Service
	loads *loadCountingStore
}

func newBehindReader(t *testing.T, database *store.Store) behindReader {
	t.Helper()
	return newBehindReaderOn(t, storetest.SecondProcess(t, database))
}

func newBehindReaderOn(t *testing.T, second *store.Store) behindReader {
	t.Helper()
	loads := &loadCountingStore{VersionedStore: NewPgVersioned(second)}
	reader := behindReader{Service: newReadCacheService(t, second, loads), loads: loads}
	holdRoomsResident(t, reader.Service)
	return reader
}

func (r behindReader) open(t *testing.T, artifactID string) {
	t.Helper()
	if err := r.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the reader's room: %v", err)
	}
}

func (r behindReader) openOneRowBehind(t *testing.T, database *store.Store, artifactID string, client crdt.ClientID) {
	t.Helper()
	writer, history := NewPgVersioned(database), newProofHistory(t, client)
	appendUpdates(t, writer, artifactID, history.write("One.\n"))
	r.open(t, artifactID)
	appendUpdates(t, writer, artifactID, history.write("One.\n\nTwo.\n"))
}

func (r behindReader) requireReadsTheStore(t *testing.T, database *store.Store, artifactID string, wholeLoads int64) string {
	t.Helper()
	if !roomBehind(t, r.Service, artifactID) {
		t.Fatal("the reader's room stands at the head, so nothing here is tested")
	}
	before := r.loads.loads.Load()
	text, token, _, err := r.TextWithTokenAndBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the room behind the head: %v", err)
	}
	if loads := r.loads.loads.Load() - before; loads != wholeLoads {
		t.Errorf("the read of the room behind the head loaded the whole document %d times, want %d", loads, wholeLoads)
	}
	if storedText, storedToken := storedMarkdown(t, database, artifactID), tokenOfStored(t, database, artifactID); text != storedText || token != storedToken {
		t.Fatalf("the read of the room behind the head = %q (token %s), want the stored document %q (token %s)", text, token, storedText, storedToken)
	}
	return text
}

func TestAReadBehindTheHeadLoadsNothingWhole(t *testing.T) {
	t.Parallel()
	for name, invalid := range map[string]bool{"an edit that waited and then fits": false, "an edit that waited and then breaks the document": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			writer, artifactID, history := storeGuardedHistoryIn(t, database, invalid, false)
			reader := newBehindReader(t, database)
			reader.open(t, artifactID)
			appendUpdates(t, writer, artifactID, history.predecessor)
			if guardedMarkerCount(t, database, artifactID) == 0 {
				t.Fatal("no stored row holds an edit that waits, so nothing here is tested")
			}
			text := reader.requireReadsTheStore(t, database, artifactID, 0)
			if landed := strings.Contains(text, "before landed"); landed == invalid {
				t.Fatalf("the read = %q; the edit that waited shows: %t, want %t", text, landed, !invalid)
			}
		})
	}
	for name, folded := range map[string]struct {
		keep       int
		wholeLoads int64
	}{
		"a history folded up to the room's own version":      {keep: 2},
		"a history folded past it, which takes a whole load": {keep: 1, wholeLoads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "folded")
			writer, history := NewPgVersioned(database), newProofHistory(t, 501)
			appendUpdates(t, writer, artifactID, history.write("One.\n"), history.write("One.\n\nTwo.\n"))
			reader := newBehindReader(t, database)
			reader.open(t, artifactID)
			appendUpdates(t, writer, artifactID, history.write("One.\n\nTwo.\n\nThree.\n"))
			if deleted, err := writer.Compact(context.Background(), artifactID, folded.keep); err != nil || deleted == 0 {
				t.Fatalf("fold the stored history to %d rows = %d, %v; want rows folded", folded.keep, deleted, err)
			}
			if text := reader.requireReadsTheStore(t, database, artifactID, folded.wholeLoads); !strings.Contains(text, "Three.") {
				t.Fatalf("the read = %q, want the newest row", text)
			}
		})
	}
}

func TestAReadShowsAHistoryPrunedAndAppendedToAgainAtTheRoomsOwnVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "pruned")
	writer, history := NewPgVersioned(database), newProofHistory(t, 601)
	kept, pruned := history.write("Kept.\n"), history.write("Pruned.\n")
	appendUpdates(t, writer, artifactID, kept, pruned)
	reader := newBehindReader(t, database)
	reader.open(t, artifactID)
	if err := writer.PruneAfter(context.Background(), artifactID, 1, nil); err != nil {
		t.Fatalf("prune the newest version: %v", err)
	}
	appendUpdates(t, writer, artifactID, newProofHistory(t, 602, kept).write("Appended.\n"))
	if roomBehind(t, reader.Service, artifactID) {
		t.Fatal("the stored head is not the room's own version, so the head alone shows the change")
	}
	text, token, _, err := reader.TextWithTokenAndBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if storedToken := tokenOfStored(t, database, artifactID); text != "Appended.\n" || token != storedToken {
		t.Fatalf("the read = %q (token %s), want the stored document %q (token %s)", text, token, "Appended.\n", storedToken)
	}
}

func TestAReadBehindAnUnreadableNewerRowFailsAsALoadDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "unreadable")
	writer := NewPgVersioned(database)
	appendUpdates(t, writer, artifactID, newProofHistory(t, 611).write("Kept.\n"))
	reader := newBehindReader(t, database)
	reader.open(t, artifactID)
	appendUpdates(t, writer, artifactID, []byte{})
	if !roomBehind(t, reader.Service, artifactID) {
		t.Fatal("the reader's room stands at the head, so nothing here is tested")
	}
	if _, err := writer.LoadDocument(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("a load of a history that ends with an empty update ended with %v, want %v", err, ErrDocumentUnloadable)
	}
	if text, _, _, err := reader.TextWithTokenAndBlocks(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("the read of a room behind an empty update = %q, %v; want %v, as a load ends", text, err, ErrDocumentUnloadable)
	}
}

func TestNewerRowsOnACopyEqualTheWholeHistory(t *testing.T) {
	t.Parallel()
	histories := map[string][]storedRow{}
	fixtures := readHistoryFixtures(t)
	for index, fixture := range fixtures {
		histories[fixture.Name] = rowsOf(documentHistory(t, fixture.update, fixtures[(index+1)%len(fixtures)].update)...)
	}
	for name, invalid := range map[string]bool{"a waiting edit that fits": false, "a waiting edit that breaks the document": true} {
		f := makeGuardedHistory(t, invalid)
		rows := rowsOf(f.base, f.update, f.predecessor)
		ranges, err := insertedRanges(f.update)
		if err != nil || len(ranges) == 0 {
			t.Fatalf("%s: the waiting edit inserts nothing: %v", name, err)
		}
		var markers []string
		for _, inserted := range ranges {
			markers = append(markers, fmt.Sprintf("[%d, %d, %d, 2]", inserted.client, inserted.clock, inserted.length))
		}
		rows[1].markers = []byte("[" + strings.Join(markers, ", ") + "]")
		histories[name] = rows
	}
	for name, rows := range histories {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := readDocument(t, "the whole history", wholeHistory(t, rows))
			for held := range len(rows) + 1 {
				sent := slices.DeleteFunc(slices.Clone(rows), func(row storedRow) bool {
					return row.version <= int64(held) && row.markers == nil
				})
				doc := copyOfRoom(openedRoom(t, rows[:held]))
				if err := addRows(doc, storedBounds{}, sent); err != nil {
					t.Fatalf("apply the rows after version %d to a copy of the room: %v", held, err)
				}
				if got := readDocument(t, "the copy", doc); got != want {
					t.Fatalf("a room of the first %d rows, with the rest on a copy, reads\n%+v\nwant the whole history\n%+v", held, got, want)
				}
			}
		})
	}
}

func rowsOf(updates ...[]byte) []storedRow {
	rows := make([]storedRow, 0, len(updates))
	for index, update := range updates {
		rows = append(rows, storedRow{version: int64(index + 1), update: update})
	}
	return rows
}

func wholeHistory(t *testing.T, rows []storedRow) *crdt.Doc {
	t.Helper()
	kept, guarded := make([][]byte, 0, len(rows)), make([]guardedPart, 0, len(rows))
	for _, row := range rows {
		update, cut, err := splitGuardedBlob(row.update, row.markers)
		if err != nil {
			t.Fatalf("cut row %d: %v", row.version, err)
		}
		kept = append(kept, update)
		guarded = append(guarded, cut)
	}
	doc, err := documentThrough(t.Context(), nil, "the whole history", persistence.Version(len(rows)), memoryUpdates(kept), maxUpdateItems)
	if err != nil {
		t.Fatalf("read the whole history: %v", err)
	}
	for _, part := range guarded {
		if err := restoreGuardedScratch(doc, part); err != nil {
			t.Fatalf("judge the whole history's guarded part: %v", err)
		}
	}
	return doc
}

func openedRoom(t *testing.T, rows []storedRow) *crdt.Doc {
	t.Helper()
	kept, guarded, err := cutStoredRows(&guardedCuts{}, rows)
	if err != nil {
		t.Fatalf("cut the rows the room opens with: %v", err)
	}
	live := copyPageDocument(t, kept, 9001)
	(&Service{}).installPageUpdateCheck("the opened room", live)
	live.SetGuardedRefusalNote(func(*crdt.ApplyView, []crdt.ID, error) {})
	if len(guarded.update) > 0 {
		if err := live.ApplyGuardedUpdateV1(guarded.update); err != nil {
			t.Fatalf("park the edit that waits: %v", err)
		}
	}
	return live
}

func TestACursorSaysWhatItsDocumentHoldsWhileAWriteWaitsToPublish(t *testing.T) {
	t.Parallel()
	cursor := &roomCursor{through: 4}
	require := func(when string, inDocument, through int64) {
		t.Helper()
		if gotDocument, got := cursor.heldInDocument(), cursor.heldThrough(); gotDocument != inDocument || got != through {
			t.Fatalf("%s, the document holds every version through %d and the cursor counts through %d, want %d and %d", when, gotDocument, got, inDocument, through)
		}
	}
	takeUnpublishedVersion(cursor, 6)
	require("with version 6 committed above a gap", 4, 4)
	advanceRoomCursor(cursor, 5)
	require("with the gap filled", 5, 6)
	takeUnpublishedVersion(cursor, 6)
	cursor.publishedVersion(6)
	require("with version 6 taken twice and published once", 6, 6)
	takeUnpublishedVersion(cursor, 6)
	require("with a version taken that the room holds", 6, 6)
}

func TestAnOpenDocumentHoldsTheStoredHeadOnlyOnceTheWriteIsInIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "One.\n")
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	live := service.srv.GetDoc(artifactID)
	cursor := service.cursorOf(live)
	stored := historyHead{head: cursor.heldThrough() + 1, generation: cursor.historyGeneration()}
	takeUnpublishedVersion(cursor, persistence.Version(stored.head))
	if service.roomHoldsHead(live, stored) {
		t.Error("the open document counts as current while it lacks a write that is committed")
	}
	cursor.publishedVersion(persistence.Version(stored.head))
	if !service.roomHoldsHead(live, stored) {
		t.Error("the open document counts as behind once the write is in it")
	}
}

func tokenOfStored(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	_, token, err := renderTokenTree(persistedProofTree(t, database, artifactID))
	if err != nil {
		t.Fatalf("render the stored document's token: %v", err)
	}
	return token
}
