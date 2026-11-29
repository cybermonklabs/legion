package docs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	// Serial: it holds a history of a million items, and run with this file's other tests, no race
	// detector, it peaked at 535 MiB resident, and at 1.6 GiB under the race detector (a build Job,
	// 2026-11-28).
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
	if !errors.Is(refused, ErrDocumentTooLarge) || !strings.Contains(refused.Error(), roomUnanswered) || !strings.Contains(refused.Error(), uploadAfterAnswer) {
		t.Fatalf("the upload beside a process that does not answer answered %v, want the decode cap's refusal naming that process and saying to upload again later", refused)
	}
	if after := historyCountOf(t, service, artifactID); after != historyBefore {
		t.Fatalf("the refused upload left the stored history %+v, want it as it was, %+v", after, historyBefore)
	}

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

// rebuildUpload refuses a rebuild wherever a room of the document may be open, as the decode cap's
// refusal with the next step for that cause, and leaves the stored history as it was: a process
// that does not answer whether it holds a room, another rebuild of the document, a room that loads
// in this process after the write read the document cold, and a fork the write read warm from a
// resident room. With none of those it stores the seed as the document's whole history and the
// replaced history's clients as retired. Each attempt calls rebuildUpload on a small document
// inside a joined write; it does not weigh the live state against the cap, its caller does.
func TestAnUploadsRebuildRefusesWhereARoomMayBeOpen(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "Text.\n")
	ctx := context.Background()
	attempt := func(meanwhile func()) error {
		t.Helper()
		return joinedWrite(service, func(ctx context.Context) error {
			op, err := service.openLiveOperation(ctx, artifactID)
			if err != nil {
				return err
			}
			defer op.abandon()
			meanwhile()
			valid, err := service.readForkTree(op.fork)
			if err != nil {
				return err
			}
			_, _, err = service.rebuildUpload(ctx, &op, valid.Node())
			return err
		})
	}
	refused := func(name string, err error, cause, next string, history historyCount) {
		t.Helper()
		if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), next) {
			t.Fatalf("%s: the rebuild answered %v, want the decode cap's refusal naming %q and %q", name, err, cause, next)
		}
		if after := historyCountOf(t, service, artifactID); after != history {
			t.Fatalf("%s: the refused rebuild left the stored history %+v, want it as it was, %+v", name, after, history)
		}
	}

	history := historyCountOf(t, service, artifactID)
	leave := silentMember(t, service)
	refused("a member that does not answer", attempt(func() {}), roomUnanswered, uploadAfterAnswer, history)
	leave()

	// A rebuild that starts after the write's read: one that starts before it refuses the read
	// itself (refuseIfRebuilding).
	refused("another rebuild of the document", attempt(func() { service.rebuilding.Store(artifactID, struct{}{}) }), roomRebuilding, readThenUpload, history)
	service.rebuilding.Delete(artifactID)

	refused("a room that loads after the cold read", attempt(func() {
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Errorf("open the document's room: %v", err)
		}
	}), roomOpenHere, closeThenUpload, history)
	refused("a warm fork", attempt(func() {}), roomOpenHere, closeThenUpload, history)

	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	if err := attempt(func() {}); err != nil {
		t.Fatalf("with no room anywhere the rebuild answered %v, want it stored", err)
	}
	if after := historyCountOf(t, service, artifactID); after.rows != 1 || after.head != history.head+1 {
		t.Fatalf("the rebuild left the stored history %+v, want one update at head %d", after, history.head+1)
	}
	retired, err := readRetiredClients(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	if len(retired) == 0 {
		t.Fatal("the rebuild stored no retired client, want the replaced history's")
	}
}

// A browser that held a document before its rebuild still holds the replaced history, and the
// whole-state message it sends when it connects again hands all of it back. The room refuses an
// update carrying a struct or a delete range of a client the document's rebuilds retired, which it
// read from the store at its load, before the apply, and closes that browser with the code the
// editor answers by loading the document afresh. An update of any other client reaches the apply.
func TestARebuiltRoomRefusesTheHistoryItReplaced(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "Text.\n")
	if _, err := service.store.Pool.Exec(context.Background(),
		`insert into doc_retired_clients (artifact_id, client) values ($1, 7)`, artifactID); err != nil {
		t.Fatalf("store the document's retired client: %v", err)
	}
	state := crdt.EncodeStateAsUpdateV1(loadDocument(t, NewPgVersioned(service.store), artifactID).Doc, nil)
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
		{"an edit of the rebuilt history", newProofHistory(t, 8, state).write("Text.\n\nNew.\n"), false},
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

// silentMember connects to service's database as a room-sync member that answers no query: a
// process whose listener connection stands but which does not answer (roomQueries.askMembers).
// The returned func closes it; a test that fails first has it closed when it ends.
func silentMember(t *testing.T, service *Service) func() {
	t.Helper()
	config, err := pgx.ParseConfig(service.store.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("read the test database's connection settings: %v", err)
	}
	config.RuntimeParams["application_name"] = ListenerApplicationPrefix + "silent-process"
	member, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect as a member that answers no query: %v", err)
	}
	testcleanup.Add(t, func() { _ = member.Close(context.Background()) })
	return func() {
		if err := member.Close(context.Background()); err != nil {
			t.Fatalf("close the member that answers no query: %v", err)
		}
	}
}

// historyCount is a document's stored history as a test compares it: how many updates it holds,
// and the version it stands at.
type historyCount struct {
	rows int
	head int64
}

// historyCountOf is artifactID's stored history now.
func historyCountOf(t *testing.T, service *Service, artifactID string) historyCount {
	t.Helper()
	var history historyCount
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&history.rows, &history.head); err != nil {
		t.Fatalf("read the stored history: %v", err)
	}
	return history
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
