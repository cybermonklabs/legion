package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestABatchOverUnreadBlocksMovesListItemsAsOverAWholeDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown, moved, before, after string
	}{
		{"an item before the first one of its list", "Intro.\n\n- alpha\n- bravo\n- charlie\n\nTail.\n", "charlie", "alpha", ""},
		{"an item out of a loose list into a tight one", "- alpha\n\n- bravo\n\nMiddle.\n\n- one\n- two\n\nTail.\n", "bravo", "", "one"},
		{"an item back into an earlier list", "- alpha\n- bravo\n\nMiddle.\n\n- one\n\n- two\n\nTail.\n", "two", "alpha", ""},
		{"the only item of a list", "- alpha\n- bravo\n\nMiddle.\n\n- one\n\nTail.\n", "one", "", "bravo"},
		{"a paragraph into an item of an earlier list", "- alpha\n- bravo\n\nMiddle.\n\nMoved.\n\nTail.\n", "Moved.", "", "alpha"},
		{"a paragraph out of an item", "Intro.\n\n- alpha\n\n  more\n- bravo\n\nMiddle.\n\nTail.\n", "more", "Middle.", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.Parse(row.markdown)
			if err != nil {
				t.Fatalf("parse the document: %v", err)
			}
			pmdoc.EnsureBlockIDs(tree)
			ops := []model.EditOp{{Op: "move", Block: blockIDOfText(t, tree, row.moved), Before: row.before, After: row.after}}
			whole, err := applyOperations(tree, ops)
			if err != nil {
				t.Fatalf("move the block in the whole document: %v", err)
			}
			want, err := whole.tree.Whole()
			if err != nil {
				t.Fatalf("read the whole document after the move: %v", err)
			}
			underSparseBatch(t, tree, func(sparse *sparseBatch, before string) error {
				batch, err := applyBatch(sparseBatchTree(sparse), ops, nil, before, notInTransaction)
				if err != nil {
					return err
				}
				if _, read := sparse.doc.Block(len(tree.Children) - 1); read {
					t.Error("the batch read the last block, which the move leaves alone")
				}
				read := sparse.spliceRead(batch.tree)
				for index := range batch.tree.Blocks() {
					if _, err := read(index); err != nil {
						return err
					}
				}
				got, err := batch.tree.Whole()
				if err != nil {
					return err
				}
				if !got.EqualWithBlockIDs(want) {
					t.Errorf("the batch makes the document\n%s\nwant, as over the whole document,\n%s", renderedOf(t, got), renderedOf(t, want))
				}
				return nil
			})
		})
	}
}

func renderedOf(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	return markdown
}
