package pmdoc

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// The anchor marks a streamed pass reads:
// docs sums a size over the first occurrence of each mark identity in document order, and takes
// that sum beside the token from one pass over the live document. The test below holds the
// sequence the pass hands its visitor to the sequence a walk of the whole tree's nodes over their
// marks gives, on the corpus, on a document whose marks carry ids, and with a block substituted.

// markSeen is one mark a pass reported: its type and its attributes as the document holds them.
type markSeen struct {
	markType string
	attrs    MarkAttrs
}

// marksOfTree is every mark of tree, in document order, as a walk of its nodes gives them.
func marksOfTree(tree *Node) []markSeen {
	var marks []markSeen
	Walk(tree, func(node *Node) bool {
		for _, mark := range node.Marks {
			marks = append(marks, markSeen{markType: mark.Type, attrs: mark.Attrs})
		}
		return true
	})
	return marks
}

// sameMarks reports how two mark sequences differ, or "" when they do not.
func sameMarks(got, want []markSeen) string {
	if len(got) != len(want) {
		return fmt.Sprintf("the pass reads %d marks; the tree holds %d (%v against %v)", len(got), len(want), got, want)
	}
	for index := range got {
		if got[index].markType != want[index].markType || !markAttrsEqual(got[index].attrs, want[index].attrs) {
			return fmt.Sprintf("mark %d is %v; the tree holds %v", index, got[index], want[index])
		}
	}
	return ""
}

// TestTheStreamedMarksAreTheTreesMarks holds the mark visitor of P1's pass to the whole tree's
// marks, with and without a block the change substitutes, and holds the token the pass answers to
// the one it answers without a visitor.
func TestTheStreamedMarksAreTheTreesMarks(t *testing.T) {
	t.Parallel()
	rows := []namedTree{{
		name: "marks carrying ids",
		tree: document(
			paragraphOf(
				textOf("plain "),
				textOf("flagged", Mark{Type: "proofFlagged", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("f1")}}}),
				textOf(" and ", Mark{Type: "strong"}),
				textOf("asked", Mark{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("a1")}, carried: carriedAttrs{"state": "open"}}}),
			),
			&Node{Type: "blockquote", Children: []*Node{paragraphOf(
				textOf("quoted ", Mark{Type: "emphasis"}),
				textOf("flagged again", Mark{Type: "proofFlagged", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("f1")}}}),
			)}},
		),
	}}
	for _, named := range corpusTrees(t) {
		rows = append(rows, named)
	}
	for _, named := range rows {
		t.Run(named.name, func(t *testing.T) {
			t.Parallel()
			doc, fragment := yjsDocument(t, named.tree)
			var whole *Node
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				var err error
				whole, err = ReadInTransaction(txn, fragment)
				return err
			}); err != nil {
				t.Fatalf("read the document: %v", err)
			}
			got, token := streamedMarks(t, doc, fragment, nil, nil)
			if diff := sameMarks(got, marksOfTree(whole)); diff != "" {
				t.Errorf("over the live document: %s", diff)
			}
			var want string
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				var err error
				want, err = StreamDocumentToken(txn, fragment, nil, nil)
				return err
			}); err != nil {
				t.Fatalf("the streamed token: %v", err)
			}
			if token != want {
				t.Errorf("the pass with a visitor answers the token %q; without one it answers %q", token, want)
			}

			// The same pass with the last block substituted: a touched block's marks are its
			// node's, read where the block stands.
			index := len(whole.Children) - 1
			changed := paragraphOf(
				textOf("changed ", Mark{Type: "strong"}),
				textOf("and flagged", Mark{Type: "proofFlagged", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("f2")}}}),
			)
			substituted := document(append(append([]*Node{}, whole.Children[:index]...), changed)...)
			got, _ = streamedMarks(t, doc, fragment, []int{index}, []*Node{changed})
			if diff := sameMarks(got, marksOfTree(substituted)); diff != "" {
				t.Errorf("with block %d substituted: %s", index, diff)
			}
		})
	}
}

// streamedMarks is the marks the pass reports for the document fragment holds with its block
// touched[i] replaced by blocks[i], and the token it answers.
func streamedMarks(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) ([]markSeen, string) {
	t.Helper()
	var seen []markSeen
	var token string
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		var err error
		token, err = StreamDocumentTokenAndMarks(txn, fragment, touched, blocks, func(markType string, attrs MarkAttrs) {
			seen = append(seen, markSeen{markType: markType, attrs: cloneMarkAttrs(attrs)})
		})
		return err
	}); err != nil {
		t.Fatalf("the streamed marks: %v", err)
	}
	return seen, token
}
