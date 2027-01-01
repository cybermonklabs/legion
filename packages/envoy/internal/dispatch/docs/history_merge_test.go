package docs

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	rewrittenComment = "c1"
	rewrittenQuote   = "quick brown fox"
)

func TestAMergedStateReadsAsTheOldOne(t *testing.T) {
	t.Parallel()
	state, readBack, misread, err := fold(context.Background(), memoryUpdates(rewrittenRows(t)), maxUpdateItems)
	if err != nil || misread != nil {
		t.Fatalf("fold the rewritten document: %v, misread %v", err, misread)
	}
	want := readState(t, "the old state", state)
	held := crdt.CaptureSnapshot(readBack)
	tree, err := treeOf(readBack)
	if err != nil {
		t.Fatalf("read the rewritten document: %v", err)
	}
	if _, quote, found := pmdoc.FindMark(tree, string(MarkComment), rewrittenComment); !found || quote != rewrittenQuote {
		t.Fatalf("the comment covers %q in the old state, want %q", quote, rewrittenQuote)
	}

	merged, err := NewPgVersioned(nil).mergeDeleted(context.Background(), state, readBack)
	if err != nil {
		t.Fatalf("merge the deleted items: %v", err)
	}
	if len(merged) >= len(state) {
		t.Fatalf("the merged state is %d bytes, want fewer than the old state's %d", len(merged), len(state))
	}
	requireReadsAs(t, "the merged state", merged, want)
	doc := newDocumentCopy()
	if err := decodeStoredState(doc, merged); err != nil {
		t.Fatalf("decode the merged state: %v", err)
	}
	if !crdt.EqualSnapshots(held, crdt.CaptureSnapshot(doc)) {
		t.Fatal("the merged state holds other clocks or deleted ranges than the old one")
	}
}

func TestACompactionKeepsUpdatesThatWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "waits")
	stored, missing := waitingHistory(t)
	appendUpdates(t, versioned, artifactID, stored...)
	want, readBack, misread, err := fold(context.Background(), memoryUpdates(stored), maxUpdateItems)
	if err != nil || misread != nil {
		t.Fatalf("fold the stored rows: %v, misread %v", err, misread)
	}
	if !parks(readBack) {
		t.Fatal("no stored update waits for the missing one")
	}
	if _, err := treeOf(readBack); err != nil {
		t.Fatalf("read the integrated prefix while its later update waits: %v", err)
	}
	merged := newDocumentCopy()
	if err := decodeStoredState(merged, want); err != nil {
		t.Fatalf("copy the folded fixture: %v", err)
	}
	crdt.RunGC(merged)
	if size := len(crdt.EncodeStateAsUpdateV1(merged, nil)); size >= len(want) {
		t.Fatalf("merging the fixture leaves %d bytes, want fewer than its %d bytes before the merge", size, len(want))
	}

	compactAged(t, versioned, database, artifactID)
	requireOneStoredRow(t, database, artifactID, want)
	appendUpdates(t, versioned, artifactID, missing)
	requireLoadReadsAs(t, versioned, artifactID, "the document once the missing update came", readMerged(t, append(stored, missing)))
}

func waitingHistory(t *testing.T) (stored [][]byte, missing []byte) {
	t.Helper()
	stored = rewrittenRows(t)
	writer := newDocumentCopy(crdt.WithClientID(300))
	for index, update := range stored {
		if err := decodeStoredState(writer, update); err != nil {
			t.Fatalf("open the writer at row %d: %v", index+1, err)
		}
	}
	tree, err := treeOf(writer)
	if err != nil {
		t.Fatalf("read the rewritten prefix: %v", err)
	}
	added, err := pmdoc.Parse("Words that arrive last.\n")
	if err != nil {
		t.Fatalf("parse the missing paragraph: %v", err)
	}
	tree.Children = append(tree.Children, added.Children...)
	before := writer.StateVector()
	fragment := writer.GetXmlFragment(fragmentName)
	if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the missing paragraph: %v", err)
	}
	missing = crdt.EncodeStateAsUpdateV1(writer, before)
	before = writer.StateVector()
	paragraphs := fragment.Children()
	text := paragraphs[len(paragraphs)-1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Words that wait. ", nil) })
	return append(stored, crdt.EncodeStateAsUpdateV1(writer, before)), missing
}

func requireOneStoredRow(t *testing.T, database *store.Store, artifactID string, want []byte) {
	t.Helper()
	rows := storedRows(t, database, artifactID)
	if len(rows) != 1 {
		t.Fatalf("the compaction left %d rows, want 1", len(rows))
	}
	if !bytes.Equal(rows[0].update, want) {
		t.Fatalf("the compaction stored a state of %d bytes, want the one the rows folded to, %d bytes", len(rows[0].update), len(want))
	}
}

func rewrittenRows(t *testing.T) [][]byte {
	t.Helper()
	server := crdt.New(crdt.WithClientID(100), crdt.WithFormatCleanup(false))
	var history [][]byte
	step := func(change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
		t.Helper()
		before := server.StateVector()
		fragment := server.GetXmlFragment(fragmentName)
		if err := server.TransactE(func(txn *crdt.Transaction) error { return change(txn, fragment) }); err != nil {
			t.Fatalf("write row %d: %v", len(history)+1, err)
		}
		history = append(history, crdt.EncodeStateAsUpdateV1(server, before))
	}
	written := func(rewrite int) *pmdoc.Node {
		t.Helper()
		tree, err := pmdoc.Parse(fmt.Sprintf("Kept: the quick brown fox.\n\n"+
			"Rewrite %[1]d says **word%[1]d** and `code%[1]d` beside [link%[1]d](https://example.test/%[1]d).\n\n"+
			"- first point of rewrite %[1]d\n- second point of rewrite %[1]d\n", rewrite))
		if err != nil {
			t.Fatalf("parse rewrite %d: %v", rewrite, err)
		}
		return tree
	}
	marks := server.GetMap(marksMapName)
	step(func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree := written(0)
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			return err
		}
		marks.Set(txn, rewrittenComment, map[string]any{"kind": "comment", "text": "Is it quick?"})
		_, err := markQuoteInTxn(txn, fragment, tree, rewrittenQuote, nil, nil,
			MarkSpec{Kind: MarkComment, ID: rewrittenComment, By: model.Actor{Kind: "user", ID: "alice"}})
		return err
	})
	for rewrite := 1; rewrite <= 5; rewrite++ {
		server = crdt.New(crdt.WithClientID(crdt.ClientID(100+rewrite)), crdt.WithFormatCleanup(false))
		for _, update := range history {
			if err := crdt.ApplyUpdateV1(server, update, nil); err != nil {
				t.Fatalf("load the document for rewrite %d: %v", rewrite, err)
			}
		}
		step(func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			tree, err := treeOfTransaction(txn, fragment)
			if err != nil {
				return err
			}
			tree.Children = append(tree.Children[:1:1], written(rewrite).Children[1:]...)
			return pmdoc.Update(txn, fragment, tree)
		})
	}
	return history
}
