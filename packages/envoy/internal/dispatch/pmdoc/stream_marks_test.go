package pmdoc

import (
	"fmt"
	"maps"
	"math"
	"reflect"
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

// TestTheStreamedMarksAreTheTreesMarks holds the token pass's mark visitor to the whole tree's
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
	rows = append(rows, corpusTrees(t)...)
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
		token, err = StreamDocumentTokenAndMarks(txn, fragment, touched, blocks, nil, func(markType string, attrs MarkAttrs) {
			seen = append(seen, markSeen{markType: markType, attrs: cloneMarkAttrs(attrs)})
		})
		return err
	}); err != nil {
		t.Fatalf("the streamed marks: %v", err)
	}
	return seen, token
}

// linkDenseDocument is paragraphs paragraphs of eight words each, every word a link of its own
// target, which a read keeps as one marked run each.
func linkDenseDocument(paragraphs int) *Node {
	doc := &Node{Type: "doc"}
	for paragraph := range paragraphs {
		block := paragraphOf()
		for word := range 8 {
			href := fmt.Sprintf("https://example.com/%d/%d", paragraph, word)
			block.Children = append(block.Children, textOf(fmt.Sprintf("w%d ", word), Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href)}}}))
		}
		doc.Children = append(doc.Children, block)
	}
	return doc
}

// TestTheStreamedTokenDecodesNoMarkedRun holds the streamed token, and the pass that hands its
// visitor the anchor marks beside it, to allocating nothing for a marked run: a document of ten
// times the link runs allocates no more in either pass.
//
//nolint:paralleltest // testing.AllocsPerRun refuses a parallel test.
func TestTheStreamedTokenDecodesNoMarkedRun(t *testing.T) {
	allocations := func(paragraphs int, pass func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error) float64 {
		doc, fragment := yjsDocument(t, linkDenseDocument(paragraphs))
		return testing.AllocsPerRun(5, func() {
			if err := doc.TransactE(func(txn *crdt.Transaction) error { return pass(txn, fragment) }); err != nil {
				t.Fatalf("the streamed pass: %v", err)
			}
		})
	}
	for _, row := range []struct {
		name string
		pass func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error
	}{
		{"the token", func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			_, err := StreamDocumentToken(txn, fragment, nil, nil)
			return err
		}},
		{"the token with the anchor marks", func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			_, err := StreamDocumentTokenAndMarks(txn, fragment, nil, nil, AnchorMark, func(string, MarkAttrs) {})
			return err
		}},
	} {
		few, many := allocations(20, row.pass), allocations(200, row.pass)
		t.Logf("%s: %.0f allocations over 160 link runs, %.0f over 1,600", row.name, few, many)
		if many > few+16 {
			t.Errorf("%s allocates %.0f times over 1,600 link runs and %.0f over 160; want no allocation for a marked run", row.name, many, few)
		}
	}
}

// TestTextRunAttributesCompareAsReflectDeepEqualDoes holds the comparison that splits a text's
// runs (sameYTextRunAttrs), which the live walk, the reader and Update share, to the answer
// reflect.DeepEqual gives over every shape a Yjs attribute value takes: strings, numbers, bools,
// nil, bytes, and maps and arrays nested in each other, the same map or array on both sides among
// them.
func TestTextRunAttributesCompareAsReflectDeepEqualDoes(t *testing.T) {
	t.Parallel()
	sharedNaNMap := map[string]any{"value": math.NaN()}
	sharedNaNArray := []any{math.NaN()}
	link := func(href string) map[string]any { return map[string]any{"href": href} }
	rows := []struct {
		name string
		a, b any
		want bool
	}{
		{"equal strings", "x", "x", true},
		{"different strings", "x", "y", false},
		{"a string and nil", "x", nil, false},
		{"nil and nil", nil, nil, true},
		{"equal bools", true, true, true},
		{"different bools", true, false, false},
		{"equal floats", 1.5, 1.5, true},
		{"zero and negative zero", 0.0, math.Copysign(0, -1), true},
		{"NaN and NaN", math.NaN(), math.NaN(), false},
		{"equal integers", int64(3), int64(3), true},
		{"an integer and the same float", int64(3), 3.0, false},
		{"a float32 and the same float64", float32(1.5), 1.5, false},
		{"equal float32s", float32(1.5), float32(1.5), true},
		{"a Go int and an int64", 3, int64(3), false},
		{"equal bytes", []byte("ab"), []byte("ab"), true},
		{"nil bytes and empty bytes", []byte(nil), []byte{}, false},
		{"links of one target", link("https://a"), link("https://a"), true},
		{"links of two targets", link("https://a"), link("https://b"), false},
		{"a link and its target with a title", link("https://a"), map[string]any{"href": "https://a", "title": "t"}, false},
		{"a missing key and a nil value", map[string]any{"a": nil}, map[string]any{"b": nil}, false},
		{"nil values under one key", map[string]any{"a": nil}, map[string]any{"a": nil}, true},
		{"a nil map and an empty map", map[string]any(nil), map[string]any{}, false},
		{"two empty maps", map[string]any{}, map[string]any{}, true},
		{"one map holding NaN", sharedNaNMap, sharedNaNMap, true},
		{"two maps holding NaN", sharedNaNMap, map[string]any{"value": math.NaN()}, false},
		{"a map and an array", map[string]any{}, []any{}, false},
		{"equal arrays", []any{"a", 1.0, true, nil}, []any{"a", 1.0, true, nil}, true},
		{"arrays in another order", []any{"a", "b"}, []any{"b", "a"}, false},
		{"arrays of two lengths", []any{"a"}, []any{"a", "a"}, false},
		{"a nil array and an empty array", []any(nil), []any{}, false},
		{"one array holding NaN", sharedNaNArray, sharedNaNArray, true},
		{"two arrays holding NaN", sharedNaNArray, []any{math.NaN()}, false},
		{"a typed array and an array", []string{"a"}, []any{"a"}, false},
		{
			"equal nested values",
			map[string]any{"id": "c1", "range": []any{map[string]any{"from": 1.0, "to": int64(4)}}, "open": true},
			map[string]any{"id": "c1", "range": []any{map[string]any{"from": 1.0, "to": int64(4)}}, "open": true},
			true,
		},
		{
			"nested values apart three levels down",
			map[string]any{"id": "c1", "range": []any{map[string]any{"from": 1.0, "to": int64(4)}}},
			map[string]any{"id": "c1", "range": []any{map[string]any{"from": 1.0, "to": int64(5)}}},
			false,
		},
	}
	for _, row := range rows {
		for _, order := range [][2]any{{row.a, row.b}, {row.b, row.a}} {
			a, b := crdt.Attributes{"mark": order[0]}, crdt.Attributes{"mark": order[1]}
			if deep := maps.EqualFunc(a, b, reflect.DeepEqual); deep != row.want {
				t.Fatalf("%s: reflect.DeepEqual answers %v; the row says %v", row.name, deep, row.want)
			}
			if got := sameYTextRunAttrs(a, b); got != row.want {
				t.Errorf("%s: the run comparison answers %v of %#v and %#v; reflect.DeepEqual answers %v", row.name, got, order[0], order[1], row.want)
			}
		}
	}
}
