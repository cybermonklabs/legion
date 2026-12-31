package docs

import (
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func underSparseBatch(t *testing.T, tree *pmdoc.Node, use func(sparse *sparseBatch, before string) error) {
	t.Helper()
	service := &Service{}
	service.startBlockWork()
	write := &liveWrite{}
	write.scope = &blockWorkScope{service: service, write: write}
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); err != nil {
		t.Fatalf("measure the document's blocks: %v", err)
	}
	if err := newDocumentCopy().TransactE(func(txn *crdt.Transaction) error {
		fragment := txn.GetXmlFragment(fragmentName)
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			return err
		}
		sparse, err := service.newSparseBatch(write, txn, fragment, pmdoc.ServedSchema(), layout.ForEdit(), markdown, false)
		if err != nil {
			return err
		}
		marks, _ := anchorMarkSum()
		before, err := sparse.tokenWithMarks(marks)
		if err != nil {
			return err
		}
		return use(sparse, before)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestABatchOverUnreadBlocksRecordsTheMarksItRemovesAsOverAWholeDocument(t *testing.T) {
	t.Parallel()
	text := func(words string, comments ...string) *pmdoc.Node {
		node := &pmdoc.Node{Type: "text", Text: words}
		for _, id := range comments {
			node.Marks = append(node.Marks, pmdoc.Mark{Type: string(MarkComment), Attrs: testRecordMarkAttrs(id, "user:alice")})
		}
		return node
	}
	paragraph := func(id string, runs ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)}, Children: runs}
	}
	for _, row := range []struct {
		name    string
		blocks  []*pmdoc.Node
		ops     []model.EditOp
		removed int
	}{
		{"the marks of a deleted block", []*pmdoc.Node{
			paragraph("a", text("Alpha "), text("one", "c1"), text(" two", "c2")), paragraph("b", text("Bravo.")), paragraph("c", text("Charlie", "c3")),
		}, []model.EditOp{{Op: "delete", Block: "a"}}, 2},
		{"a mark that goes on in a block that no operation reads", []*pmdoc.Node{
			paragraph("a", text("Alpha "), text("one", "c1")), paragraph("b", text("Bravo", "c1"), text(" on.")), paragraph("c", text("Charlie.")),
		}, []model.EditOp{{Op: "delete", Block: "a"}}, 0},
		{"a mark that stands apart in two blocks", []*pmdoc.Node{
			paragraph("a", text("Alpha", "c1"), text(" ends.")), paragraph("b", text("Bravo.")), paragraph("c", text("Charlie", "c1")),
		}, []model.EditOp{{Op: "delete", Block: "a"}}, 1},
		{"a mark in the later of two blocks under one id", []*pmdoc.Node{
			paragraph("a", text("Alpha.")), paragraph("b", text("Bravo.")), paragraph("a", text("Charlie "), text("marked", "c1"), text(" ends.")), paragraph("d", text("Delta.")),
		}, []model.EditOp{{Op: "delete", Find: "marked"}}, 1},
		{"a mark that one operation splits and the next leaves so", []*pmdoc.Node{
			paragraph("a", text("Alpha "), text("one", "c1")), paragraph("b", text("two", "c1"), text(" Bravo.")), paragraph("c", text("Charlie.")),
		}, []model.EditOp{{Op: "insert", After: "one", Markdown: "Between."}, {Op: "delete", Find: "Alpha "}}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := &pmdoc.Node{Type: "doc", Children: row.blocks}
			want, err := applyOperations(tree, row.ops)
			if err != nil {
				t.Fatalf("apply the operations to the whole document: %v", err)
			}
			if len(want.removedMarks) != row.removed {
				t.Fatalf("the operations remove the marks %+v from the whole document, want %d", want.removedMarks, row.removed)
			}
			underSparseBatch(t, tree, func(sparse *sparseBatch, before string) error {
				got, err := applyBatch(sparseBatchTree(sparse), row.ops, nil, before, notInTransaction)
				if err != nil {
					return err
				}
				if len(got.removedMarks)+len(want.removedMarks) > 0 && !reflect.DeepEqual(got.removedMarks, want.removedMarks) {
					t.Errorf("the batch records the removed marks %+v, want %+v as over the whole document", got.removedMarks, want.removedMarks)
				}
				if _, read := sparse.doc.Block(len(row.blocks) - 1); read {
					t.Error("the batch read a block that no operation names")
				}
				return nil
			})
		})
	}
}
