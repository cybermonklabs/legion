package docs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An upload over a document whose live state the items of its earlier versions took to the decode
// cap is taken, and the document's history is rebuilt from the upload alone. Before, the 127th
// whole version of a 12 KB document of 4,096 paragraphs was refused with CAP_EXCEEDED ("this change
// would leave the document's live state past the 1048576 items ygo decodes in one update"), though
// the same text as a new document holds 1.6% of that cap: the live state keeps every item each
// version deleted. Here the stored history stands just under the cap, as those versions leave it,
// with an open comment anchored to the paragraph every version keeps; the upload is written as the
// upload route writes it (WriteDocumentText). The rebuilt history is one update of the upload's own
// items. The comment keeps its anchor mark and its margin record, the kept paragraph keeps its block
// id, the version the upload writes stands at the rebuilt head, and the replaced history's client
// is listed as retired, so a browser holding that history cannot hand it back.
func TestAnUploadPastTheDecodeCapRebuildsTheDocument(t *testing.T) {
	// Serial: it holds a history of a million items, and run with this file's two other tests, no
	// race detector, it peaked at 488 MiB resident (a build Job, 2026-11-28).
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	const kept, commentID = "Kept paragraph.", "00000000-0000-4000-8000-000000000031"
	version := func(letter rune, paragraphs int) string {
		var markdown strings.Builder
		markdown.WriteString(kept + "\n\n")
		for range paragraphs {
			markdown.WriteString(string(letter) + "\n\n")
		}
		return markdown.String()
	}
	// The history as whole uploads leave it: each version written over the last as an upload
	// writes it, parsed over the tree before it so the kept paragraph keeps its block id
	// (pmdoc.ParseForWrite) and written into the same document (pmdoc.Update), then stored as one
	// update, as compaction folds such rows. Every version adds the same items, so the versions that
	// fit are counted from the first two, and a third of the margin left under the cap is room for
	// the comment's mark and margin record.
	const margin = 64
	writer := crdt.New(crdt.WithClientID(7))
	fragment := writer.GetXmlFragment(fragmentName)
	var tree *pmdoc.Node
	write := func(index int) {
		t.Helper()
		next, err := pmdoc.ParseForWrite(version(rune('a'+index%26), 4096), tree)
		if err != nil {
			t.Fatalf("parse version %d: %v", index+1, err)
		}
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) }); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
		tree = next
	}
	items := func() uint64 {
		t.Helper()
		count, ok := updateItems(crdt.EncodeStateAsUpdateV1(writer, nil))
		if !ok {
			t.Fatal("the history names more than one client")
		}
		return count
	}
	write(0)
	first := items()
	write(1)
	added := items() - first
	versions := 2 + int((maxUpdateItems-margin-first)/added) - 1
	for index := 2; index < versions; index++ {
		write(index)
	}
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	if count, _ := updateItems(stored); count > maxUpdateItems-margin || count+added <= maxUpdateItems-margin {
		t.Fatalf("%d versions left %d items, %d each, want the history within %d items under the cap of %d", versions, count, added, margin, maxUpdateItems)
	}
	writer, tree = nil, nil
	appendUpdates(t, NewPgVersioned(service.store), artifactID, stored)
	stored = nil

	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, kept, nil); err != nil {
		t.Fatalf("mark the comment's anchor: %v", err)
	}
	anchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: commentID, Version: 1, Quote: kept})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
	`, commentID, anchor); err != nil {
		t.Fatalf("create the anchored comment: %v", err)
	}
	if err := joinedProjectMark(service, artifactID, commentID, MarkRecord{Kind: "comment", By: "user:alice", Text: "Anchored comment"}, alice); err != nil {
		t.Fatalf("write the comment's margin record: %v", err)
	}
	before, err := service.storedTree(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	keptID := before.Children[0].Attrs[pmdoc.BlockIDAttr]
	before = nil

	// Twice the paragraphs, so the upload's own items take the live state past the cap whatever
	// part of the margin the history left.
	upload := version('z', 8192)
	precondition := liveDocumentToken(t, service, artifactID)
	var written WrittenText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, service, artifactID, upload, alice, nil, false, precondition)
		return err
	}); err != nil {
		t.Fatalf("upload the version past the decode cap: %v", err)
	}

	var rows int
	var head int64
	if err := service.store.Pool.QueryRow(ctx, `
		select count(*), coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&rows, &head); err != nil {
		t.Fatalf("read the stored history: %v", err)
	}
	if rows != 1 {
		t.Fatalf("the stored history holds %d updates after the upload, want the one the rebuild seeded", rows)
	}
	var cursor int64
	var markdown string
	if err := service.store.Pool.QueryRow(ctx, `
		select doc_update_version, markdown from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, written.Version.Number).Scan(&cursor, &markdown); err != nil {
		t.Fatalf("read the upload's version: %v", err)
	}
	if cursor != head || markdown != written.Markdown {
		t.Fatalf("the upload's version stands at update %d holding %d bytes, want the rebuilt head %d holding the upload's %d bytes", cursor, len(markdown), head, len(written.Markdown))
	}
	if text, err := service.Text(ctx, artifactID); err != nil || text != written.Markdown {
		t.Fatalf("the document reads %d bytes (%v), want the upload's %d", len(text), err, len(written.Markdown))
	}

	loaded := loadDocument(t, NewPgVersioned(service.store), artifactID)
	if count, ok := updateItems(crdt.EncodeStateAsUpdateV1(loaded.Doc, nil)); !ok || count*16 > maxUpdateItems {
		t.Fatalf("the rebuilt history holds %d items, want under a 16th of the cap of %d: the upload's own 8,193 paragraphs and the margin", count, maxUpdateItems)
	}
	after, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("read the rebuilt tree: %v", err)
	}
	if id := after.Children[0].Attrs[pmdoc.BlockIDAttr]; id != keptID {
		t.Fatalf("the kept paragraph's block id is %v after the rebuild, want %v", id, keptID)
	}
	if !holdsMark(after, MarkComment, commentID) {
		t.Fatal("the rebuilt document holds no mark of the open comment")
	}
	record, ok := loaded.Doc.GetMap(marksMapName).Get(commentID)
	if fields, isMap := record.(map[string]any); !ok || !isMap || fields["text"] != "Anchored comment" {
		t.Fatalf("the rebuilt margin holds %#v for the comment, want its record", record)
	}
	if _, retired := retiredClientsOf(loaded.Doc)[7]; !retired {
		t.Fatalf("the rebuilt history lists %v as retired, want the replaced history's client 7 among them", retiredClientsOf(loaded.Doc))
	}
	if stored := loadCommentAnchor(t, service, commentID); stored.Orphaned || stored.MarkID != commentID || stored.Quote != kept {
		t.Fatalf("the comment's anchor is %+v after the rebuild, want its mark over %q", stored, kept)
	}
}

// An upload's rebuild runs only while no room of the document is open, as a person's does: one
// resident in this process, or one another rebuild holds, refuses it, and the upload's refusal is
// the decode cap's with what to do next. With the room gone the same check lets it run.
func TestAnUploadsRebuildWaitsForTheDocumentsRoom(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "Text.\n")
	where := func() (string, error) {
		t.Helper()
		var where string
		err := joinedWrite(service, func(ctx context.Context) (err error) {
			tx, _ := txFromContext(ctx)
			where, err = service.holdRoomForRebuild(ctx, tx, artifactID, service.roomHeld)
			return err
		})
		return where, err
	}
	if got, err := where(); err != nil || got != "" {
		t.Fatalf("with no room open the rebuild's check answers %q (%v), want none", got, err)
	}
	if _, rebuilding := service.rebuilding.Load(artifactID); rebuilding {
		t.Fatal("the check's transaction ended and left the document marked as rebuilding")
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the document's room: %v", err)
	}
	if got, err := where(); err != nil || got != roomOpenHere {
		t.Fatalf("with the room open the rebuild's check answers %q (%v), want %q", got, err, roomOpenHere)
	}
	service.rebuilding.Store(artifactID, struct{}{})
	_, err := where()
	service.rebuilding.Delete(artifactID)
	if !errors.Is(err, ErrDocumentLive) {
		t.Fatalf("under another rebuild the check answers %v, want ErrDocumentLive", err)
	}
	refusal := uploadRebuildRefused(roomOpenHere)
	if !errors.Is(refusal, ErrDocumentTooLarge) || !strings.Contains(refusal.Error(), "1048576 items") ||
		!strings.Contains(refusal.Error(), "Close it in every browser, then upload again after two minutes") {
		t.Fatalf("the upload's refusal is %v, want the decode cap's, saying what to do", refusal)
	}
}

// A browser that held a document before its rebuild still holds the replaced history, and the
// whole-state message it sends when it connects again hands all of it back. The room refuses an
// update carrying a struct or a delete range of a client the rebuilt history lists as retired,
// before the apply, and closes that browser with the code the editor answers by loading the
// document afresh. An update of any other client reaches the apply.
func TestARebuiltRoomRefusesTheHistoryItReplaced(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	tree, err := pmdoc.Parse("Text.\n")
	if err != nil {
		t.Fatalf("parse the rebuilt text: %v", err)
	}
	seed, err := rebuiltSeed(asUploaded(tree), nil, map[crdt.ClientID]uint64{7: 3}, nil)
	if err != nil {
		t.Fatalf("seed the rebuilt history: %v", err)
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, seed)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the rebuilt room: %v", err)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the rebuilt room is not resident")
	}
	deletes := encoding.NewEncoder()
	for _, value := range []uint64{0, 1, 7, 1, 0, 1} {
		deletes.WriteVarUint(value)
	}
	for _, test := range []struct {
		name    string
		update  []byte
		refused bool
	}{
		{"the replaced history's structs", newProofHistory(t, 7).write("Old text.\n"), true},
		{"a delete range of the replaced history", deletes.Bytes(), true},
		{"an edit of the rebuilt history", newProofHistory(t, 8, seed).write("Text.\n\nNew.\n"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			applied := false
			err := service.onPeerUpdate(websocket.PeerUpdateInfo{Room: artifactID, Doc: live, Update: test.update}, func() error {
				applied = true
				return nil
			})
			var closed *websocket.PeerClose
			if refused := errors.As(err, &closed); refused != test.refused || applied == test.refused {
				t.Fatalf("the hook answered %v and applied the update %t, want it refused %t", err, applied, test.refused)
			}
			if test.refused && closed.Code != documentSchemaCloseCode {
				t.Fatalf("the refusal closes the browser with %d, want %d, which the editor answers by loading the document again", closed.Code, documentSchemaCloseCode)
			}
		})
	}
}

// holdsMark reports whether tree's text carries a mark of kind whose id is id.
func holdsMark(tree *pmdoc.Node, kind MarkKind, id string) bool {
	found := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			if mark.Type == string(kind) && mark.Attrs["id"] == id {
				found = true
			}
		}
		return !found
	})
	return found
}
