//go:build !race

package docs

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func lettersBehindAMissingOne(client crdt.ClientID, letters int) []byte {
	return lettersWithGaps(client, letters, letters)
}

func lettersWithGaps(client crdt.ClientID, letters, run int) []byte {
	return lettersAfter(crdt.ID{Client: client}, crdt.ID{Client: client, Clock: 1}, "x", letters, run)
}

func lettersAfter(origin, first crdt.ID, letter string, letters, run int) []byte {
	const skip, letterWithOrigin = 10, 0x80 | 4
	enc := encoding.NewEncoder()
	enc.WriteVarUint(1)
	enc.WriteVarUint(uint64(letters + (letters-1)/run))
	enc.WriteVarUint(uint64(first.Client))
	enc.WriteVarUint(first.Clock)
	clock := first.Clock
	for index := range letters {
		if index > 0 && index%run == 0 {
			enc.WriteUint8(skip)
			enc.WriteVarUint(1)
			clock++
		}
		enc.WriteUint8(letterWithOrigin)
		enc.WriteVarUint(uint64(origin.Client))
		enc.WriteVarUint(origin.Clock)
		enc.WriteVarString(letter)
		clock++
	}
	enc.WriteVarUint(0)
	return enc.Bytes()
}

//nolint:paralleltest // it holds an edit of about a million items.
func TestACompactionBesideALargeWaitingPartLeavesTheDocumentAsItIs(t *testing.T) {
	ctx, database := t.Context(), storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	p, f := NewPgVersioned(database), makeGuardedHistory(t, false)
	appendUpdates(t, p, room, f.base, f.predecessor)
	if _, _, err := p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: lettersBehindAMissingOne(73, maxUpdateItems-1)}); err != nil {
		t.Fatalf("store the part that waits: %v", err)
	}
	stored := storedRows(t, database, room)
	before, err := loadRoomHistory(ctx, p, room)
	if err != nil {
		t.Fatalf("read the document before the compaction: %v", err)
	}

	if result := compactAged(t, p, database, room); result.outcome != compactUnfoldable {
		t.Errorf("the compaction answered %+v, want the rows left as they are", result)
	}
	if rows := storedRows(t, database, room); len(rows) != len(stored) {
		t.Errorf("the document has %d rows after the compaction, want %d", len(rows), len(stored))
	}
	after, err := loadRoomHistory(ctx, p, room)
	if err != nil {
		t.Fatalf("read the document after the compaction: %v", err)
	}
	if !bytes.Equal(after.Update, before.Update) || !slices.EqualFunc(after.guarded.updates, before.guarded.updates, bytes.Equal) {
		t.Error("the compaction changed the document or the part that waits")
	}
}

func storeWaitingRow(t *testing.T, database *store.Store, room string, update []byte) {
	t.Helper()
	ranges, err := insertedRanges(update)
	if err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := database.Pool.QueryRow(t.Context(), `
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $1, max(version) + 1, $2, false from doc_updates where artifact_id = $1
		returning version`, room, update).Scan(&version); err != nil {
		t.Fatalf("store the row: %v", err)
	}
	clients, clocks, lengths := rangeColumns(ranges)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
		select $1::uuid, $2::bigint, client, clock, length
		from unnest($3::bigint[], $4::bigint[], $5::bigint[]) as ranges(client, clock, length)`,
		room, version, clients, clocks, lengths); err != nil {
		t.Fatalf("store what of the row waits: %v", err)
	}
}

//nolint:paralleltest // it holds edits of about a million items.
func TestADocumentRestoresItsWaitingEditsRowByRow(t *testing.T) {
	const first, second = 600_000, 440_000
	ctx, database := context.Background(), storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	process := func() *Service {
		service := newTestServiceOn(t, storetest.SecondProcess(t, database))
		service.settle = time.Hour
		return service
	}
	open := func(service *Service) {
		t.Helper()
		if err := service.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("open the document: %v", err)
		}
	}
	requireDocument := func(when string, service *Service, want string) {
		t.Helper()
		if text, err := service.Text(ctx, room); err != nil || text != want {
			t.Errorf("%s, the document reads %q, %v, want %q", when, text, err, want)
		}
		if live := service.srv.GetDoc(room); live != nil && live.PendingStats().Guarded != first+second {
			t.Errorf("%s, %d letters wait in the room, want %d", when, live.PendingStats().Guarded, first+second)
		}
	}

	earlier := process()
	seedServiceText(t, earlier, room, "Earlier.")
	open(earlier)
	storeWaitingRow(t, database, room, lettersWithGaps(73, first, first))
	storeWaitingRow(t, database, room, lettersWithGaps(74, second, 20))
	stored := guardedMarkerCount(t, database, room)
	if _, err := earlier.catchUpRoom(ctx, earlier.store.Pool, room, earlier.srv.GetDoc(room)); err != nil {
		t.Fatalf("catch up the room opened before the rows: %v", err)
	}
	requireDocument("in a room opened before the rows", earlier, "Earlier.\n")
	if err := earlier.Evict(ctx, room); err != nil {
		t.Fatal(err)
	}

	alice := model.Actor{Kind: "user", ID: "alice"}
	later := process()
	requireDocument("without a room", later, "Earlier.\n")
	if _, err := joinedReplaceText(later, room, "Without a room.", alice); err != nil {
		t.Errorf("edit without a room: %v", err)
	}
	open(later)
	requireDocument("after an edit without a room", later, "Without a room.\n")
	if _, err := joinedReplaceText(later, room, "In an open room.", alice); err != nil {
		t.Errorf("edit in an open room: %v", err)
	}
	if err := later.Evict(ctx, room); err != nil {
		t.Fatal(err)
	}
	open(later)
	requireDocument("after an edit in an open room", later, "In an open room.\n")
	if count := guardedMarkerCount(t, database, room); count != stored {
		t.Errorf("the document stores %d waiting ranges after the edits, want the %d from before", count, stored)
	}
}

//nolint:paralleltest // it holds edits of many items.
func TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive(t *testing.T) {
	for _, compacted := range []bool{false, true} {
		t.Run(fmt.Sprintf("after a compaction %t", compacted), func(t *testing.T) {
			landWaitingEdits(t, compacted, 120_000, 120_000)
		})
	}
}

//nolint:paralleltest // it holds edits of many items.
func TestWaitingEditsOfSeveralPartsLandAtAnOpening(t *testing.T) {
	const letters = 120_000
	for _, copies := range []int{1, 2} {
		t.Run(fmt.Sprintf("rows of the first edit %d", copies), func(t *testing.T) {
			ctx, database := context.Background(), storetest.Open(t)
			room := createDocument(t, database, "Earlier.")
			p, base := NewPgVersioned(database), makeGuardedHistory(t, false).base
			appendUpdates(t, p, room, base)
			for range copies {
				storeWaitingRow(t, database, room, lettersWithGaps(73, letters, letters))
			}
			storeWaitingRow(t, database, room, lettersAfter(crdt.ID{Client: 73, Clock: letters}, crdt.ID{Client: 74}, "z", letters, letters))
			page := copyPageDocument(t, base, 73)
			text := firstPageText(t, elementOfType(t, page.GetXmlFragment(fragmentName), "paragraph"))
			appendUpdates(t, p, room, docspeer.Transact(page, func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "y", nil) }))
			if loaded, err := loadRoomHistory(ctx, p, room); err != nil || len(loaded.guarded.updates) != copies+1 {
				t.Fatalf("the letters that wait load in %d parts, %v, want %d", len(loaded.guarded.updates), err, copies+1)
			}

			for _, opening := range []string{"first", "second"} {
				service := newTestServiceOn(t, storetest.SecondProcess(t, database))
				service.settle = time.Hour
				if err := service.warmLiveDocument(ctx, room); err != nil {
					t.Fatalf("the %s opening: %v", opening, err)
				}
				if held := service.srv.GetDoc(room).PendingStats().Guarded; held != 0 {
					t.Errorf("%d letters wait after the %s opening", held, opening)
				}
				waitForLandedAppends(t, service, room)
				if left := guardedMarkerCount(t, database, room); left != 0 {
					t.Errorf("%d waiting ranges are left after the %s opening", left, opening)
				}
				text, err := service.Text(ctx, room)
				if first, second, arrived := strings.Count(text, "x"), strings.Count(text, "z"), strings.Count(text, "y"); err != nil || first != letters || second != letters || arrived != 1 {
					t.Errorf("the %s opening reads %d letters of the first edit, %d of the second and %d of the missing one, %v, want %d, %d and 1",
						opening, first, second, arrived, err, letters, letters)
				}
			}
		})
	}
}

func landWaitingEdits(t *testing.T, compacted bool, letters ...int) {
	t.Helper()
	ctx, database := context.Background(), storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	p, base := NewPgVersioned(database), makeGuardedHistory(t, false).base
	appendUpdates(t, p, room, base)
	waiting, missing := 0, make([][]byte, 0, len(letters))
	for index, count := range letters {
		client := crdt.ClientID(73 + index)
		page := copyPageDocument(t, base, client)
		text := firstPageText(t, elementOfType(t, page.GetXmlFragment(fragmentName), "paragraph"))
		missing = append(missing, docspeer.Transact(page, func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "y", nil) }))
		if _, _, err := p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: lettersWithGaps(client, count, count)}); err != nil {
			t.Fatalf("store the letters of client %d that wait: %v", client, err)
		}
		waiting += count
	}
	parts := len(letters)
	if compacted {
		if result := compactAged(t, p, database, room); result.outcome != compactCompacted {
			t.Fatalf("the compaction answered %+v, want the rows folded", result)
		}
		parts = 1
	}
	if loaded, err := loadRoomHistory(ctx, p, room); err != nil || len(loaded.guarded.updates) != parts {
		t.Fatalf("the letters that wait load in %d parts, %v, want %d", len(loaded.guarded.updates), err, parts)
	}

	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	reopen := func() *crdt.Doc {
		t.Helper()
		if err := service.Evict(ctx, room); err != nil {
			t.Fatalf("close the document: %v", err)
		}
		if err := service.warmLiveDocument(ctx, room); err != nil {
			t.Fatalf("open the document: %v", err)
		}
		return service.srv.GetDoc(room)
	}
	reopen()
	live := reopen()
	if held := live.PendingStats().Guarded; held != waiting {
		t.Fatalf("%d letters wait in the document that was closed and opened again, want %d", held, waiting)
	}
	appendUpdates(t, p, room, missing...)
	if _, err := service.catchUpRoom(ctx, service.store.Pool, room, live); err != nil {
		t.Fatalf("take in the edits that were missing: %v", err)
	}
	waitForLandedAppends(t, service, room)
	if left := guardedMarkerCount(t, database, room); left != 0 {
		t.Errorf("%d waiting ranges are left once the missing edits arrived", left)
	}
	reopen()
	text, err := service.Text(ctx, room)
	if landed, arrived := strings.Count(text, "x"), strings.Count(text, "y"); err != nil || landed != waiting || arrived != len(missing) {
		t.Errorf("the stored document reads %d of the letters that waited and %d of the edits that were missing, %v, want %d and %d", landed, arrived, err, waiting, len(missing))
	}
}
