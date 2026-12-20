//go:build !race

// This file holds the rebuild of an upload past the decode cap, which the race build does not
// compile. The rebuild runs only past maxUpdateItems, a constant 1 << 20 items, so the history this
// test builds cannot be smaller. The test starts no goroutine of its own: the refusal and the
// rebuild run on its goroutine. The rebuild's concurrent paths stay under the detector in the
// parallel tests of upload_rebuild_test.go. docs_norace_test, a plain build (BUILD.bazel), runs it
// at full size.

package docs

import (
	"context"
	"encoding/json"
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
	appendUpdates(t, testVersioned(t, service.store), artifactID, historyBelowDecodeCap(t, kept))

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
	keptID := before.Children[0].Attrs.BlockID
	before = nil

	// Twice the paragraphs, so the upload's own items take the live state past the cap whatever
	// part of the margin the history left.
	upload := kept + "\n\n" + strings.Repeat("z\n\n", 8192)
	uploadIt := func() (WrittenText, error) {
		precondition := liveDocumentToken(t, service, artifactID)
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

	loaded := loadDocument(t, testVersioned(t, service.store), artifactID)
	if count, ok := UpdateItems(crdt.EncodeStateAsUpdateV1(loaded.Doc, nil)); !ok || count*16 > maxUpdateItems {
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
	if _, listed := retired[capHistoryClient]; !listed {
		t.Fatalf("the document's retired clients are %v, want the replaced history's client %d among them", retired, capHistoryClient)
	}
	if stored := loadCommentAnchor(t, service, commentID); stored.Orphaned || stored.MarkID != commentID || stored.Quote != kept {
		t.Fatalf("the comment's anchor is %+v after the rebuild, want its mark over %q", stored, kept)
	}
}

// capHistoryClient is the one client that writes historyBelowDecodeCap's history, and the client a
// rebuild of that history retires.
const capHistoryClient = 7

// historyBelowDecodeCap is the history whole versions leave a document, as uploads write them,
// until one more version would pass the decode cap. Each version is lead, then 4,096 paragraphs of
// one letter, parsed over the tree before it so lead's paragraphs keep their block ids
// (pmdoc.ParseForWrite) and written into the same document (pmdoc.Update); the live state keeps
// every item the versions before it deleted. It is one update of capHistoryClient, as compaction
// folds such rows. Every version adds the same items, so the versions that fit are counted from the
// first two, and the margin left under the cap is room for a comment's mark and margin record but
// less than one more version.
func historyBelowDecodeCap(t *testing.T, lead string) []byte {
	t.Helper()
	const margin = 64
	writer := crdt.New(crdt.WithClientID(capHistoryClient))
	fragment := writer.GetXmlFragment(fragmentName)
	var tree *pmdoc.Node
	write := func(index int) {
		t.Helper()
		markdown := lead + "\n\n" + strings.Repeat(string('a'+rune(index%26))+"\n\n", 4096)
		next, err := pmdoc.ParseForWrite(markdown, tree)
		if err != nil {
			t.Fatalf("parse version %d: %v", index+1, err)
		}
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) }); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
		tree = next
	}
	items := func(update []byte) uint64 {
		t.Helper()
		count, ok := UpdateItems(update)
		if !ok {
			t.Fatal("the history names more than one client")
		}
		return count
	}
	write(0)
	first := items(crdt.EncodeStateAsUpdateV1(writer, nil))
	write(1)
	added := items(crdt.EncodeStateAsUpdateV1(writer, nil)) - first
	versions := 1 + int((maxUpdateItems-margin-first)/added)
	for index := 2; index < versions; index++ {
		write(index)
	}
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	if count := items(stored); count > maxUpdateItems-margin || count+added <= maxUpdateItems-margin {
		t.Fatalf("%d versions left %d items, %d each, want the history within one version of %d items", versions, count, added, maxUpdateItems-margin)
	}
	return stored
}
