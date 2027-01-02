//go:build !race

package docs

import (
	"bytes"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func lettersBehindAMissingOne(client crdt.ClientID, letters int) []byte {
	enc := encoding.NewEncoder()
	enc.WriteVarUint(1)
	enc.WriteVarUint(uint64(letters))
	enc.WriteVarUint(uint64(client))
	enc.WriteVarUint(1)
	for clock := range uint64(letters) {
		enc.WriteUint8(0x80 | 4)
		enc.WriteVarUint(uint64(client))
		enc.WriteVarUint(clock)
		enc.WriteVarString("x")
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
	if !bytes.Equal(after.Update, before.Update) || !bytes.Equal(after.guarded.update, before.guarded.update) {
		t.Error("the compaction changed the document or the part that waits")
	}
}
