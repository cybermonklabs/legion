package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestTransactionHeldReadersMatchWholeReader(t *testing.T) {
	t.Parallel()
	corpus, err := os.ReadDir(filepath.Join("testdata", "corpus"))
	if err != nil {
		t.Fatal(err)
	}
	if len(corpus) == 0 {
		t.Fatal("the corpus is empty")
	}
	read, refused := 0, 0
	for _, entry := range corpus {
		t.Run("corpus/"+entry.Name(), func(t *testing.T) {
			source, err := os.ReadFile(filepath.Join("testdata", "corpus", entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			tree, err := Parse(string(source))
			if err != nil {
				refused++
				t.Logf("whole parser refuses this source before a Yjs tree exists: %v", err)
				return
			}
			read++
			assertTransactionReadersAgree(t, updatedDoc(t, tree))
		})
	}
	t.Logf("corpus shapes: %d read, %d refused by the whole parser, %d total", read, refused, len(corpus))
	if read == 0 {
		t.Fatal("no corpus shape reached the readers")
	}
	for _, fx := range append(loadFixtures(t), loadFixtureFile(t, "plan-with-pull-request.json")...) {
		t.Run("fixture/"+fx.Name, func(t *testing.T) {
			doc := crdt.New()
			if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
				t.Fatal(err)
			}
			assertTransactionReadersAgree(t, doc)
		})
	}
	for _, row := range textScriptCases() {
		t.Run("script/"+row.name, func(t *testing.T) {
			assertTransactionReadersAgree(t, runTextScript(row.script))
		})
	}
	for _, row := range itemsCases() {
		t.Run("items/"+row.name, func(t *testing.T) {
			assertTransactionReadersAgree(t, itemsDoc(row.items()...))
		})
	}
}

func assertTransactionReadersAgree(t *testing.T, doc *crdt.Doc) {
	t.Helper()
	fragment := doc.GetXmlFragment("prosemirror")
	want, wantErr := ReadUnshared(fragment)
	if wantErr == nil {
		if got, whole := liveWalkRanges(t, fragment), wholeReadRanges(want.Node()); !reflect.DeepEqual(got, whole) {
			t.Fatalf("live positions:\n%v\nwhole-read positions:\n%v", got, whole)
		}
	}
	doc.Transact(func(txn *crdt.Transaction) {
		got, gotErr := ReadUnsharedInTransaction(txn, fragment)
		assertReaderRefusal(t, gotErr, wantErr)
		if gotErr == nil && readerDump(got.Node()) != readerDump(want.Node()) {
			t.Fatalf("held read:\n%s\nwhole read:\n%s", readerDump(got.Node()), readerDump(want.Node()))
		}
		next := 0
		fragment.EachChild(func(index int, child crdt.XMLNode) bool {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				if text, ok := child.(*crdt.YXmlText); ok {
					nodes, _ := readUnsharedText(text, true)
					next += len(nodes)
				}
				return true
			}
			block, _, err := ReadBlockInTransaction(txn, element)
			wholeBlock, wholeErr := readElement(element, readUnsharedText, 1, true)
			assertReaderRefusal(t, err, wholeErr)
			if err == nil && readerDump(block) != readerDump(wholeBlock) {
				t.Fatalf("block %d differs from the whole reader:\n%s\nwant:\n%s", index, readerDump(block), readerDump(wholeBlock))
			}
			if wantErr == nil && err == nil && readerDump(block) != readerDump(want.Node().Children[next]) {
				t.Fatalf("block %d differs from its whole-document block", index)
			}
			next++
			return true
		})
	})
}

func liveWalkRanges(t *testing.T, fragment *crdt.YXmlFragment) []string {
	t.Helper()
	var got []string
	var open []int
	live := liveWalk{}
	live.enterElement = func(element *crdt.YXmlElement, pos int) error {
		open = append(open, len(got))
		got = append(got, fmt.Sprintf("%s %d", element.NodeName, pos))
		return nil
	}
	live.leaveElement = func(_ *crdt.YXmlElement, _, end int) error {
		at := open[len(open)-1]
		open = open[:len(open)-1]
		got[at] += fmt.Sprintf("-%d", end)
		return nil
	}
	live.closeTextNode = func(pos, end int) error {
		got = append(got, fmt.Sprintf("text %d-%d", pos, end))
		return nil
	}
	if err := live.fragment(fragment); err != nil {
		t.Fatalf("live walk refuses a document the whole reader reads: %v", err)
	}
	return got
}

func wholeReadRanges(tree *Node) []string {
	var ranges []string
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		if node.Type != "doc" {
			ranges = append(ranges, fmt.Sprintf("%s %d-%d", node.Type, pos, end))
		}
		return true
	})
	return ranges
}

func assertReaderRefusal(t *testing.T, got, want error) {
	t.Helper()
	if got == nil && want == nil {
		return
	}
	if got != nil && want != nil && errors.Is(got, ErrSchema) == errors.Is(want, ErrSchema) &&
		(got.Error() == want.Error() || isMarkValueError(got) && isMarkValueError(want)) {
		return
	}
	t.Fatalf("held reader refuses %v; whole reader refuses %v", got, want)
}

func TestTransactionReaderContentRefusalsMatchStrictReader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		item *crdt.Item
		want string
	}{
		{"string embed", embedItem("x"), "unsupported Yjs text embed string"},
		{"empty string embed", embedItem(""), "unsupported Yjs text embed string"},
		{"map embed", embedItem(map[string]any{"x": 1.0}), "unsupported Yjs text embed map[string]interface {}"},
		{"nil embed", embedItem(nil), "unsupported Yjs text embed <nil>"},
		{"binary", contentItem(crdt.NewContentBinary([]byte{1})), "unsupported Yjs text content *crdt.ContentBinary"},
		{"Any", contentItem(crdt.NewContentAny(1.0)), "unsupported Yjs text content *crdt.ContentAny"},
		{"JSON", contentItem(crdt.NewContentJSON("x")), "unsupported Yjs text content *crdt.ContentJSON"},
		{"deleted content", contentItem(crdt.NewContentDeleted(1)), "unsupported Yjs text content *crdt.ContentDeleted"},
		{"deleted item", deleted(embedItem(7.0)), ""},
		{"string", stringItem("ok"), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := itemsDoc(row.item)
			fragment := doc.GetXmlFragment("prosemirror")
			element := fragment.Children()[0].(*crdt.YXmlElement)
			doc.Transact(func(txn *crdt.Transaction) {
				_, strictErr := ReadInTransaction(txn, fragment)
				got := TransactionReaderError(element)
				assertReaderRefusal(t, got, strictErr)
				if row.want != "" {
					want := fmt.Errorf("%w: %s", ErrSchema, row.want)
					if got == nil || got.Error() != want.Error() {
						t.Fatalf("content refusal %v, want %v", got, want)
					}
				}
				if flagged := TransactionReaderRefuses(element); flagged != (row.want != "") {
					t.Fatalf("content refusal flag %t, want %t", flagged, row.want != "")
				}
				if _, flagged, _ := ReadBlockInTransaction(txn, element); flagged != (row.want != "") {
					t.Fatalf("block read refusal flag %t, want %t", flagged, row.want != "")
				}
			})
		})
	}
}

func TestTransactionHeldReaderOwnsAttributes(t *testing.T) {
	t.Parallel()
	doc := itemsDoc(formatItem("strong", map[string]any{"extra": []any{"mark"}}), stringItem("a"))
	fragment := doc.GetXmlFragment("prosemirror")
	element := fragment.Children()[0].(*crdt.YXmlElement)
	var held *Node
	doc.Transact(func(txn *crdt.Transaction) {
		element.SetAttributeValue(txn, BlockIDAttr, "duplicate")
		element.SetAttributeValue(txn, "unknown", map[string]any{"list": []any{"node"}})
		var err error
		held, _, err = ReadBlockInTransaction(txn, element)
		if err != nil {
			t.Fatal(err)
		}
	})
	before := readerDump(held)
	raw, _ := element.GetAttributeValue("unknown")
	if live, ok := raw.(map[string]any); ok {
		if list, ok := live["list"].([]any); ok && len(list) == 1 {
			list[0] = "changed"
		}
	}
	text := element.Children()[0].(*crdt.YXmlText)
	if format, ok := yTextStart(text).Content.(*crdt.ContentFormat); ok {
		if live, ok := format.Val.(map[string]any); ok {
			if list, ok := live["extra"].([]any); ok && len(list) == 1 {
				list[0] = "changed"
			}
		}
	}
	if got := readerDump(held); got != before {
		t.Fatalf("the owned block changed with live attribute storage:\n%s\nwant:\n%s", got, before)
	}
	if held.ID() != "duplicate" || !reflect.DeepEqual(held.Attrs.carried["unknown"], map[string]any{"list": []any{"node"}}) {
		t.Fatalf("block id or unknown attributes changed: %#v", held.Attrs)
	}
}

func TestTransactionHeldReadersRejectMissingInputs(t *testing.T) {
	t.Parallel()
	if _, err := ReadUnsharedInTransaction(nil, nil); !errors.Is(err, ErrSchema) {
		t.Fatalf("missing transaction: %v", err)
	}
	if _, _, err := ReadBlockInTransaction(nil, crdt.NewYXmlElement("paragraph")); !errors.Is(err, ErrSchema) {
		t.Fatalf("missing transaction: %v", err)
	}
	crdt.New().Transact(func(txn *crdt.Transaction) {
		if _, _, err := ReadBlockInTransaction(txn, nil); !errors.Is(err, ErrSchema) {
			t.Fatalf("missing element: %v", err)
		}
	})
}
