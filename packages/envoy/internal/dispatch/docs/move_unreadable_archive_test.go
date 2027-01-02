//go:build testhooks

package docs

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestIndependentParagraphEditsWithAnUnreadableMoveArchive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, room := newTestService(t)
	service.settle = time.Hour
	database, versioned := service.store, service.persistence.pgVersioned()
	seedServiceText(t, service, room, "copper bells.\n\nvelvet curtains.\n\nwild violets.\n")
	settleCurrentGeneration(t, service, room)
	server := newTestServer(t, service)
	stale := dialWritableStatusFramePage(t, server.URL, room)
	stale.handshake()
	seed := movePeerPageParagraphs(t, stale)
	if len(seed) != 3 {
		t.Fatalf("the typist has %+v, want three paragraphs", seed)
	}
	fragment := stale.doc.GetXmlFragment(fragmentName)
	var editErr error
	late := docspeer.Transact(stale.doc, func(tx *crdt.Transaction) {
		editErr = typeInto("Weathered ", seed[0].id)(tx, fragment)
	})
	if editErr != nil || len(late) == 0 {
		t.Fatalf("capture the original edit at the source owner: %d bytes, %v", len(late), editErr)
	}
	takeQueryOwner(t, service, room)
	if _, err := joinedApplyOps(service, room, []model.EditOp{
		{Op: "move", Block: seed[0].id, After: "block:" + seed[1].id},
	}, editingSession, liveDocumentToken(t, service, room)); err != nil {
		t.Fatalf("activate the move archive: %v", err)
	}
	if result := compactAged(t, versioned, database, room); result.outcome != compactCompacted || result.deleted == 0 {
		t.Fatalf("compact the healthy move archive ahead of the fault: %+v", result)
	}
	if rows := storedRows(t, database, room); len(rows) != 1 {
		t.Fatalf("the healthy compaction left rows %v, want one folded row", rowVersions(rows))
	}

	page := dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	const firstID = "before-archive-fault"
	firstChar, enter := parkedParagraph(t, page.doc, firstID, "x")
	sendMovePeerFrame(t, page, ygsync.EncodeUpdate(enter), "Enter before the archive fault")

	page = dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	const secondID = "after-archive-fault"
	_, secondEnter := parkedParagraph(t, page.doc, secondID, "unused")
	archive, err := readMoveArchive(ctx, database.Pool, room)
	if err != nil || !archive.validAt(archive.generation, archive.deletes) {
		t.Fatalf("read the healthy archive: %+v, %v", archive, err)
	}
	head := storedHead(t, database, room)
	state, err := loadMoveState(ctx, database.Pool, service.log(), room, head, archive, archive.generation, archive.deletes, nil, service.maxPendingItems)
	if err != nil || state.shadow == nil {
		t.Fatalf("read the healthy archive and its tail: %v", err)
	}
	defer state.release()
	frames := []struct {
		name string
		raw  []byte
	}{
		{"Enter after an unmoved paragraph", secondEnter},
		{"the first character in an existing empty paragraph", firstChar},
	}
	liveDeletes := crdt.DeleteSetFromDoc(state.live)
	for _, frame := range frames {
		ids, err := crdt.ContentIDsFromUpdateV1(frame.raw)
		if err != nil || ids.Inserts.IsEmpty() || ids.Deletes.IsEmpty() || !crdt.ExcludeIDSet(ids.Deletes, liveDeletes).IsEmpty() {
			t.Fatalf("%s must add fresh clocks and repeat only known deletions: %v", frame.name, err)
		}
		projected, err := projectMoveFrame(state.live, state.shadow, state.prior, frame.raw, nil)
		if err != nil {
			t.Fatalf("project %s against the healthy archive: %v", frame.name, err)
		}
		projected.Shadow.doc.Destroy()
		if !slices.Equal(frame.raw, projected.Update) || !projected.Changes.empty() {
			t.Fatalf("%s changed bytes or move history under healthy projection, so it is not independent", frame.name)
		}
	}
	projected, err := projectMoveFrame(state.live, state.shadow, state.prior, late, nil)
	if err != nil {
		t.Fatalf("project the move-dependent original against the healthy archive: %v", err)
	}
	projected.Shadow.doc.Destroy()
	if slices.Equal(late, projected.Update) || projected.Changes.empty() {
		t.Fatal("the old-view original needs no repair with a healthy archive, so the test would not witness custody")
	}
	lateIDs, err := crdt.ContentIDsFromUpdateV1(late)
	if err != nil || lateIDs.Inserts.IsEmpty() || !lateIDs.Deletes.IsEmpty() {
		t.Fatalf("the old-view original must be insert-only, got %+v, %v", lateIDs, err)
	}
	withoutArchive := state.live.Clone(crdt.WithFormatCleanup(false))
	defer withoutArchive.Destroy()
	if err := crdt.ApplyUpdateV1(withoutArchive, late, nil); err != nil {
		t.Fatalf("apply the insert-only original to the compacted live state alone: %v", err)
	}
	if parksOrGuards(withoutArchive) || !crdt.ExcludeIDSet(lateIDs.Inserts, crdt.DeleteSetFromDoc(withoutArchive)).IsEmpty() {
		t.Fatal("the live state alone did not collect the original's new clocks, so the retired-owner refusal is untested")
	}
	hiddenWriter := crdt.New()
	defer hiddenWriter.Destroy()
	keyedRoot := hiddenWriter.GetMap(fragmentName)
	hidden := docspeer.Transact(hiddenWriter, func(tx *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		keyedRoot.Set(tx, "", paragraph)
		paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, "invisible-paragraph")
	})
	visibleRoot := withoutArchive.GetXmlFragment(fragmentName)
	visibleCount := visibleRoot.Len()
	if err := crdt.ApplyUpdateV1(withoutArchive, hidden, nil); err != nil {
		t.Fatalf("apply the empty-key paragraph to the compacted live state: %v", err)
	}
	if held, err := crdt.DocContainsUpdateV1(withoutArchive, hidden); err != nil || !held || visibleRoot.Len() != visibleCount {
		t.Fatalf("the empty-key paragraph must consume clocks without adding a visible child: contained %t (%v), %d → %d children",
			held, err, visibleCount, visibleRoot.Len())
	}
	deleteWriter := state.live.Clone()
	defer deleteWriter.Destroy()
	deleteRoot := deleteWriter.GetXmlFragment(fragmentName)
	remove := docspeer.Transact(deleteWriter, func(tx *crdt.Transaction) {
		deleteRoot.Delete(tx, 0, 1)
	})
	mixed, err := crdt.MergeUpdatesV1(secondEnter, remove)
	if err != nil {
		t.Fatalf("merge Enter with a deletion of a live paragraph: %v", err)
	}
	mixedIDs, err := crdt.ContentIDsFromUpdateV1(mixed)
	if err != nil || crdt.ExcludeIDSet(mixedIDs.Deletes, liveDeletes).IsEmpty() {
		t.Fatalf("the mixed update must delete clocks the live document still holds: %v", err)
	}

	if _, err := database.Pool.Exec(ctx, `update doc_room_state set move_checkpoint = $2 where artifact_id = $1`, room, []byte{0xff}); err != nil {
		t.Fatalf("corrupt the synthetic room's checkpoint: %v", err)
	}
	damaged, err := readMoveArchive(ctx, database.Pool, room)
	if err != nil || !slices.Equal(damaged.checkpoint, []byte{0xff}) {
		t.Fatalf("read the damaged checkpoint: %x, %v", damaged.checkpoint, err)
	}
	receipt := func(raw []byte, what string) uint64 {
		t.Helper()
		previous := len(page.statuses)
		page.sendSync(ygsync.EncodeUpdate(raw))
		page.readUntil("a receipt for "+what, func() bool { return len(page.statuses) > previous })
		return page.statuses[previous]
	}
	if got := receipt(late, "the original edit against the retired owner"); got != 0 {
		t.Fatalf("the archive at risk answered the original with SyncStatus %d, want 0 so the sender keeps its raw update", got)
	}
	if got := receipt(hidden, "the empty-key paragraph outside the visible child sequence"); got != 0 {
		t.Fatalf("the archive at risk answered the invisible paragraph with SyncStatus %d, want 0", got)
	}
	if got := receipt(mixed, "Enter with a deletion of a live paragraph"); got != 0 {
		t.Fatalf("the archive at risk answered Enter with a new deletion with SyncStatus %d, want 0", got)
	}
	if got := storedHead(t, database, room); got != head {
		t.Fatalf("a refused update advanced the durable head from %d to %d", head, got)
	}
	ageUpdatesThrough(t, database, room, everyVersion, time.Hour)
	rows := storedRows(t, database, room)
	if len(rows) < 2 {
		t.Fatalf("the fault fixture has only %v, want a folded row and raw rows to protect", rowVersions(rows))
	}
	if result, err := versioned.compactRoom(ctx, room, tailRule, true); !errors.Is(err, errMoveArchiveUnavailable) {
		t.Fatalf("compaction returned %+v, %v with an unreadable checkpoint, want an archive refusal", result, err)
	}
	requireRowsAsStored(t, database, room, rows)
	independent := true
	for _, frame := range frames {
		if got := receipt(frame.raw, frame.name); got != 1 {
			t.Errorf("independent %s received SyncStatus %d with an unreadable checkpoint, want 1", frame.name, got)
			independent = false
		}
	}
	if after, err := readMoveArchive(ctx, database.Pool, room); err != nil || !reflect.DeepEqual(after, damaged) {
		t.Fatalf("ordinary frames changed the damaged checkpoint or its correspondence (read error %v)", err)
	}
	want := []movePeerParagraph{seed[1], seed[0], seed[2], {kind: "paragraph", id: firstID, text: "x"}, {kind: "paragraph", id: secondID}}
	if independent {
		after := storedRows(t, database, room)
		if len(after) != len(rows)+len(frames) || !slices.EqualFunc(after[:len(rows)], rows, sameRow) {
			t.Fatalf("independent edits did not preserve %v and append exactly %d rows: %v", rowVersions(rows), len(frames), rowVersions(after))
		}
		for i, frame := range frames {
			row := after[len(rows)+i]
			if row.version != head+int64(i)+1 || !slices.Equal(row.update, frame.raw) {
				t.Fatalf("the durable row for %s at version %d does not match its original update", frame.name, row.version)
			}
		}
		tree, err := service.storedTree(ctx, room)
		if err != nil {
			t.Fatalf("read the durable document while the checkpoint is damaged: %v", err)
		}
		if got := movePeerParagraphs(tree); !slices.Equal(got, want) {
			t.Fatalf("the durable paragraphs after the independent receipts are %+v, want %+v", got, want)
		}
		ageUpdatesThrough(t, database, room, everyVersion, time.Hour)
		after = storedRows(t, database, room)
		if result, err := versioned.compactRoom(ctx, room, tailRule, true); !errors.Is(err, errMoveArchiveUnavailable) {
			t.Fatalf("compaction after independent edits returned %+v, %v, want an archive refusal", result, err)
		}
		requireRowsAsStored(t, database, room, after)
	}
	if _, err := database.Pool.Exec(ctx, `update doc_room_state set move_checkpoint = $2 where artifact_id = $1`, room, archive.checkpoint); err != nil {
		t.Fatalf("restore the fixture's original archive bytes: %v", err)
	}
	beforeReplay := storedHead(t, database, room)
	for _, frame := range frames {
		if got := receipt(frame.raw, "the same "+frame.name+" with the exact checkpoint restored"); got != 1 {
			t.Fatalf("the intact archive answered %s with SyncStatus %d, want 1", frame.name, got)
		}
	}
	if got := storedHead(t, database, room); independent && got != beforeReplay {
		t.Fatalf("replaying the acknowledged updates advanced the durable head from %d to %d", beforeReplay, got)
	}
	if got := receipt(late, "the exact old-view original after restoring the checkpoint"); got != 1 {
		t.Fatalf("the original raw edit received SyncStatus %d after checkpoint restoration, want 1", got)
	}
	tree, err := service.storedTree(ctx, room)
	if err != nil {
		t.Fatalf("read the durable document after replay: %v", err)
	}
	want[1].text = "Weathered copper bells."
	if got := movePeerParagraphs(tree); !slices.Equal(got, want) {
		t.Fatalf("the durable paragraphs after retries are %+v, want %+v", got, want)
	}
}
