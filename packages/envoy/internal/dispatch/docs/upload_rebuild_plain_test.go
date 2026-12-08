//go:build !race

// This file holds the rebuild of an upload past the decode cap, which the race build does not
// compile. The rebuild runs only past maxUpdateItems, a constant 1 << 20 items, so the history this
// test builds cannot be smaller. The test starts no goroutine of its own: the refusal and the
// rebuild run on its goroutine. The rebuild's concurrent paths stay under the detector in the
// parallel tests of upload_rebuild_test.go. envoy-go-race-impossible's step "Test what the race
// build cannot run at all or at full size" runs it at full size.

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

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
// upload route writes it (WriteDocumentText). While another process does not answer whether it
// holds a room of the document, the upload is refused through the record (recordLiveOperation),
// and the stored history stays as it was.
// Then it is taken: the rebuilt history is one update of the upload's own items, the comment keeps
// its anchor mark and its margin record, the kept paragraph keeps its block id, every version stays,
// the upload's version stands at the rebuilt head, and the replaced history's client is stored as
// retired, outside the document.
func TestAnUploadPastTheDecodeCapRebuildsTheDocument(t *testing.T) {
	// Not parallel: it holds a history of a million items, and run with the other tests of
	// upload_rebuild_test.go, no race detector, it peaked at 535 MiB resident, and at 1.6 GiB under
	// the race detector (a build Job).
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
	// fit are counted from the first two, and the margin left under the cap is room for the
	// comment's mark and margin record.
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
	anchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: commentID, Version: 1, Quote: kept})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	// The comment's mark, its row and its margin record are one transaction, so the margin record
	// takes the fork and the rendering the mark left (applyMargin, reuseRendering) rather than
	// reading and rendering the million-item history a second time. Its anchor names version 1, the
	// document's first: the transaction saves no version, so the document's versions stay its first
	// and the upload's.
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, kept, nil); err != nil {
			return fmt.Errorf("mark the comment's anchor: %w", err)
		}
		tx, _ := txFromContext(ctx)
		if _, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, anchor)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
		`, commentID, anchor); err != nil {
			return fmt.Errorf("create the anchored comment: %w", err)
		}
		if err := service.ProjectMark(ctx, artifactID, commentID, MarkRecord{Kind: "comment", By: "user:alice", Text: "Anchored comment"}, alice); err != nil {
			return fmt.Errorf("write the comment's margin record: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("anchor the comment: %v", err)
	}
	// Both attempts name one token, of the stored tree keptID comes from: no room holds the
	// document (its settlement waits an hour), so that tree is the one a read outside any write
	// takes the token of (documentTokenForReplacement). The refused attempt leaves the stored
	// history as it was (rebuildRefused), so the token stands for the tree the retry's write
	// reads, and that write checks it under its own locks as the first attempt's does.
	before, err := service.storedTree(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	keptID := before.Children[0].Attrs.BlockID
	token, err := nodeToken(before)
	if err != nil {
		t.Fatalf("read the document's token: %v", err)
	}
	precondition := &model.EditPrecondition{Document: token}
	before = nil

	// Twice the paragraphs, so the upload's own items take the live state past the cap whatever
	// part of the margin the history left.
	upload := version('z', 8192)
	uploadIt := func() (WrittenText, error) {
		var written WrittenText
		err := joinedWrite(service, func(ctx context.Context) (err error) {
			written, err = WriteDocumentText(ctx, service, artifactID, upload, alice, nil, false, precondition)
			return err
		})
		return written, err
	}
	historyBefore := historyCountOf(t, service, artifactID)
	leave := silentMember(t, service)
	_, refused := uploadIt()
	leave()
	rebuildRefused(t, service, artifactID, "the upload beside a process that does not answer", refused, roomUnanswered, uploadAfterAnswer, historyBefore)

	written, err := uploadIt()
	if err != nil {
		t.Fatalf("upload the version past the decode cap: %v", err)
	}
	history := historyCountOf(t, service, artifactID)
	if history.rows != 1 {
		t.Fatalf("the stored history holds %d updates after the upload, want the one the rebuild seeded", history.rows)
	}
	var cursor int64
	var markdown string
	if err := service.store.Pool.QueryRow(ctx, `
		select doc_update_version, markdown from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, written.Version.Number).Scan(&cursor, &markdown); err != nil {
		t.Fatalf("read the upload's version: %v", err)
	}
	if cursor != history.head || markdown != written.Markdown {
		t.Fatalf("the upload's version stands at update %d holding %d bytes, want the rebuilt head %d holding the upload's %d bytes", cursor, len(markdown), history.head, len(written.Markdown))
	}
	var saved int
	if err := service.store.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&saved); err != nil {
		t.Fatalf("count the document's versions: %v", err)
	}
	if saved != 2 {
		t.Fatalf("the document holds %d versions after the upload, want its first and the upload's", saved)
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
	if id := after.Children[0].Attrs.BlockID; id != keptID {
		t.Fatalf("the kept paragraph's block id is %v after the rebuild, want %v", id, keptID)
	}
	if !holdsMark(after, MarkComment, commentID) {
		t.Fatal("the rebuilt document holds no mark of the open comment")
	}
	record, ok := loaded.Doc.GetMap(marksMapName).Get(commentID)
	if fields, isMap := record.(map[string]any); !ok || !isMap || fields["text"] != "Anchored comment" {
		t.Fatalf("the rebuilt margin holds %#v for the comment, want its record", record)
	}
	retired, err := readRetiredClients(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	if _, listed := retired[7]; !listed {
		t.Fatalf("the document's retired clients are %v, want the replaced history's client 7 among them", retired)
	}
	if stored := loadCommentAnchor(t, service, commentID); stored.Orphaned || stored.MarkID != commentID || stored.Quote != kept {
		t.Fatalf("the comment's anchor is %+v after the rebuild, want its mark over %q", stored, kept)
	}
}
