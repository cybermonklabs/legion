package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unsafe"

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
	assertStrictTextsMatchFrozen(t, fragment)
	doc.Transact(func(txn *crdt.Transaction) {
		strict, strictErr := ReadInTransaction(txn, fragment)
		frozen, frozenErr := readDocument(fragment, frozenStrictTextReader, true)
		assertReaderRefusal(t, strictErr, frozenErr)
		if strictErr == nil && readerDump(strict) != readerDump(frozen) {
			t.Fatalf("strict shared reader:\n%s\nfrozen strict reader:\n%s", readerDump(strict), readerDump(frozen))
		}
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
					nodes, _ := newUnsharedTexts().read(text, true)
					next += len(nodes)
				}
				return true
			}
			block, _, err := ReadBlockInTransaction(txn, element)
			wholeBlock, wholeErr := readElement(element, newUnsharedTexts().read, 1, true, nil)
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

func assertStrictTextsMatchFrozen(t *testing.T, fragment *crdt.YXmlFragment) {
	t.Helper()
	var visit func(*crdt.YXmlFragment)
	visit = func(frag *crdt.YXmlFragment) {
		frag.EachChild(func(_ int, child crdt.XMLNode) bool {
			switch node := child.(type) {
			case *crdt.YXmlElement:
				visit(&node.YXmlFragment)
			case *crdt.YXmlText:
				got, gotErr := yTextDeltaInTransaction(node)
				want, wantErr := frozenStrictTextDelta(node)
				if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want) {
					t.Fatalf("strict delta %#v (%v); frozen strict delta %#v (%v)", got, gotErr, want, wantErr)
				}
			}
			return true
		})
	}
	visit(fragment)
}

func frozenStrictTextReader(text *crdt.YXmlText, copyAttrs bool) ([]*Node, error) {
	delta, err := frozenStrictTextDelta(text)
	if err != nil {
		return nil, err
	}
	return textNodesOfDelta(delta, copyAttrs)
}

func frozenStrictTextDelta(text *crdt.YXmlText) ([]crdt.Delta, error) {
	current := make(crdt.Attributes)
	var delta []crdt.Delta
	runOpen, attrsDirty := false, false
	for item := yTextStart(text); item != nil; item = item.Right {
		if item.Deleted {
			continue
		}
		switch content := item.Content.(type) {
		case *crdt.ContentString:
			if runOpen && attrsDirty && !sameYTextRunAttrs(delta[len(delta)-1].Attributes, current) {
				runOpen = false
			}
			attrsDirty = false
			if content.Str == "" {
				continue
			}
			if runOpen {
				delta[len(delta)-1].Insert = delta[len(delta)-1].Insert.(string) + content.Str
				continue
			}
			delta = append(delta, crdt.Delta{Op: crdt.DeltaOpInsert, Insert: content.Str, Attributes: cloneYAttributes(current)})
			runOpen = true
		case *crdt.ContentFormat:
			if content.Val == nil {
				delete(current, content.Key)
			} else {
				current[content.Key] = content.Val
			}
			attrsDirty = true
		case *crdt.ContentEmbed:
			return nil, fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, content.Val)
		default:
			return nil, fmt.Errorf("%w: unsupported Yjs text content %T", ErrSchema, item.Content)
		}
	}
	return delta, nil
}

func firstParagraphText(doc *crdt.Doc) *crdt.YXmlText {
	return doc.GetXmlFragment("prosemirror").Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
}

func TestStrictTextDeltaKeepsOneChunkRunsUncopied(t *testing.T) {
	t.Parallel()
	one := crdt.NewContentString("one")
	doc := itemsDoc(contentItem(one), formatItem("strong", map[string]any{}), stringItem("tw"), stringItem("o"))
	delta, err := yTextDeltaInTransaction(firstParagraphText(doc))
	if err != nil {
		t.Fatal(err)
	}
	if len(delta) != 2 || delta[0].Insert != "one" || delta[0].Attributes != nil || delta[1].Insert != "two" || len(delta[1].Attributes) != 1 {
		t.Fatalf("strict delta %#v, want one unmarked and two strong", delta)
	}
	if unsafe.StringData(delta[0].Insert.(string)) != unsafe.StringData(one.Str) {
		t.Fatal("a one-item run copied its string")
	}
}

func TestStrictReaderRefusesContentBeforeMarks(t *testing.T) {
	t.Parallel()
	doc := itemsDoc(formatItem("strong", true), stringItem("a"), embedItem("x"))
	fragment := doc.GetXmlFragment("prosemirror")
	element := fragment.Children()[0].(*crdt.YXmlElement)
	content := fmt.Errorf("%w: unsupported Yjs text embed string", ErrSchema).Error()
	mark := fmt.Errorf("%w: mark %q attributes: want object, got bool", ErrSchema, "strong").Error()
	if _, err := ReadUnshared(fragment); err == nil || err.Error() != mark {
		t.Fatalf("unshared refusal %v, want %s", err, mark)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		if _, err := ReadInTransaction(txn, fragment); err == nil || err.Error() != content {
			t.Fatalf("strict refusal %v, want %s", err, content)
		}
		if err := TransactionReaderError(element); err == nil || err.Error() != content {
			t.Fatalf("content refusal %v, want %s", err, content)
		}
		if _, flagged, err := ReadBlockInTransaction(txn, element); !flagged || err == nil || err.Error() != mark {
			t.Fatalf("block read flag %t, refusal %v; want flagged and %s", flagged, err, mark)
		}
	})
}

func TestStrictWalkRefusesEmbedBeforeClosingItsRun(t *testing.T) {
	t.Parallel()
	text := firstParagraphText(itemsDoc(stringItem("a"), embedItem("x"), stringItem("b")))
	for _, strict := range []bool{true, false} {
		opens, closes := 0, 0
		walk := liveWalk{
			strict:        strict,
			openTextNode:  func(int, crdt.Attributes) error { opens++; return nil },
			closeTextNode: func(int, int) error { closes++; return nil },
		}
		err := walk.text(text)
		if strict && (err == nil || err.Error() != fmt.Errorf("%w: unsupported Yjs text embed string", ErrSchema).Error() || opens != 1 || closes != 0) {
			t.Fatalf("strict walk: error %v, opens %d, closes %d; want the embed refusal before the first close", err, opens, closes)
		}
		if !strict && (err != nil || opens != 3 || closes != 3 || !walk.strictRefused) {
			t.Fatalf("shared walk: error %v, opens %d, closes %d, strict content %t", err, opens, closes, walk.strictRefused)
		}
	}
}

func TestStrictAndSharedReadersRefuseTheSameDepth(t *testing.T) {
	t.Parallel()
	nested := func(depth int) (*crdt.Doc, *crdt.YXmlFragment, *crdt.YXmlElement) {
		doc := crdt.New()
		fragment := doc.GetXmlFragment("prosemirror")
		var top *crdt.YXmlElement
		doc.Transact(func(txn *crdt.Transaction) {
			holder := fragment
			for range depth {
				element := crdt.NewYXmlElement("blockquote")
				holder.InsertElement(txn, 0, element)
				if top == nil {
					top = element
				}
				holder = &element.YXmlFragment
			}
		})
		return doc, fragment, top
	}
	_, fragment, top := nested(MaxTreeDepth)
	if err := TransactionReaderError(top); err != nil {
		t.Fatalf("content refusal at the depth bound: %v", err)
	}
	if err := (&liveWalk{}).fragment(fragment); err != nil {
		t.Fatalf("shared walk at the depth bound: %v", err)
	}
	doc, fragment, top := nested(MaxTreeDepth + 1)
	want := fmt.Errorf("%w: a node %d levels deep; a document nests at most %d levels", ErrSchema, MaxTreeDepth+1, MaxTreeDepth).Error()
	same := func(name string, err error) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Fatalf("%s refuses %v, want %s", name, err, want)
		}
	}
	_, err := ReadUnshared(fragment)
	same("ReadUnshared", err)
	same("shared walk", (&liveWalk{}).fragment(fragment))
	same("TransactionReaderError", TransactionReaderError(top))
	if TransactionReaderRefuses(top) {
		t.Fatal("a block without refused content is flagged")
	}
	doc.Transact(func(txn *crdt.Transaction) {
		_, err := ReadInTransaction(txn, fragment)
		same("ReadInTransaction", err)
		_, err = ReadUnsharedInTransaction(txn, fragment)
		same("ReadUnsharedInTransaction", err)
		_, flagged, err := ReadBlockInTransaction(txn, top)
		same("ReadBlockInTransaction", err)
		if flagged {
			t.Fatal("a too-deep block without refused content is flagged")
		}
	})
}

func TestStrictReaderKeepsEachDeltaAcrossReuse(t *testing.T) {
	t.Parallel()
	first := firstParagraphText(itemsDoc(stringItem("first"), formatItem("strong", map[string]any{}), stringItem(" run")))
	second := firstParagraphText(itemsDoc(stringItem("second")))
	reader := newStrictTexts()
	kept, err := reader.deltaOf(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.deltaOf(second); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 || kept[0].Insert != "first" || kept[1].Insert != " run" || len(kept[1].Attributes) != 1 {
		t.Fatalf("the first text's delta changed when the reader read another text: %#v", kept)
	}
}

//nolint:paralleltest // testing.AllocsPerRun refuses a parallel test.
func TestStrictReaderAllocatesNoWalkPerText(t *testing.T) {
	allocations := func(paragraphs int, reader func() textReader) float64 {
		tree := &Node{Type: "doc"}
		for index := range paragraphs {
			tree.Children = append(tree.Children, paragraph(fmt.Sprintf("paragraph %d", index)))
		}
		fragment := updatedDoc(t, tree).GetXmlFragment("prosemirror")
		return testing.AllocsPerRun(5, func() {
			if _, err := readDocumentTree(fragment, reader(), true, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	perText := func(reader func() textReader) float64 {
		return (allocations(200, reader) - allocations(20, reader)) / 180
	}
	shared := perText(func() textReader { return newStrictTexts().read })
	frozen := perText(func() textReader { return frozenStrictTextReader })
	t.Logf("allocations per text: shared strict reader %.2f, frozen strict reader %.2f", shared, frozen)
	if shared > frozen+0.01 {
		t.Fatalf("the shared strict reader allocates %.2f times per text, more than the old reader's %.2f", shared, frozen)
	}
}
