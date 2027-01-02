//go:build !race

package docs

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func lettersBehindAMissingOne(client crdt.ClientID, letters int) []byte {
	return lettersWithGaps(client, letters, letters)
}

func lettersWithGaps(client crdt.ClientID, letters, run int) []byte {
	const skip, letterWithOrigin, missing = 10, 0x80 | 4, 0
	enc := encoding.NewEncoder()
	enc.WriteVarUint(1)
	enc.WriteVarUint(uint64(letters + (letters-1)/run))
	enc.WriteVarUint(uint64(client))
	enc.WriteVarUint(1)
	clock := uint64(1)
	for letter := range letters {
		if letter > 0 && letter%run == 0 {
			enc.WriteUint8(skip)
			enc.WriteVarUint(1)
			clock++
		}
		enc.WriteUint8(letterWithOrigin)
		enc.WriteVarUint(uint64(client))
		enc.WriteVarUint(missing)
		enc.WriteVarString("x")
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
	if _, _, err := p.AppendGuardedUpdate(ctx, room, lettersBehindAMissingOne(73, maxUpdateItems-1), nil); err != nil {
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
	loaded, err := later.loadForWrite(ctx, room)
	if err != nil {
		t.Fatalf("load the document for an edit: %v", err)
	}
	fork, err := loaded.fork(crdt.NewClientID())
	if err != nil {
		t.Fatalf("make the copy that an edit changes: %v", err)
	}
	if waiting := waitingIn(fork); waiting != first+second {
		t.Errorf("%d letters wait in the copy that an edit changes, want %d", waiting, first+second)
	}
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
