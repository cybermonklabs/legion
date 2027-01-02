package pmdoc

import (
	"fmt"
	"testing"
	"unsafe"

	"github.com/reearth/ygo/crdt"
)

func keptBlocksOf(fragment *crdt.YXmlFragment, schema Schema) []*Node {
	var elements []*crdt.YXmlElement
	for _, child := range fragment.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok {
			elements = append(elements, element)
		}
	}
	return ReadKeptBlocks(schema, elements)
}

func TestAReadThatTakesKeptBlocksIsOneOfTheWholeDocument(t *testing.T) {
	t.Parallel()
	taken := 0
	for _, document := range oddDocuments(t) {
		fragment := document.doc.GetXmlFragment("prosemirror")
		want, wantErr := ReadUnshared(fragment)
		for _, forgotten := range []int{-1, 0, 1} {
			name := fmt.Sprintf("%s, without block %d", document.name, forgotten)
			kept := keptBlocksOf(fragment, ServedSchema())
			if forgotten >= 0 && forgotten < len(kept) {
				kept[forgotten] = nil
			}
			read, err := ReadUnsharedKeeping(fragment, ServedSchema(), kept)
			if fmt.Sprint(err) != fmt.Sprint(wantErr) {
				t.Fatalf("%s: the read answers the error %v, and one of the whole document %v", name, err, wantErr)
			}
			if err != nil {
				continue
			}
			if !read.Node().EqualWithBlockIDs(want.Node()) {
				t.Errorf("%s: the read differs from one of the whole document", name)
			}
			assertInexactNodesAreTheUnequalOnes(t, name, fragment, read.Node(), read.inexact.nodes)
			for index, block := range kept {
				switch {
				case block == nil:
				case read.Node().Children[index] != block:
					t.Errorf("%s: block %d was read again", name, index)
				case want.inexact.nodes[want.Node().Children[index]]:
					t.Errorf("%s: block %d is kept and holds more than its node says", name, index)
				default:
					taken++
				}
			}
		}
	}
	if taken == 0 {
		t.Error("no read took a kept block")
	}
}

func TestAReadTakesNoKeptBlockOfAnotherSchemaOrAnotherOrder(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, 0, storedParagraph("one", "One."))
		fragment.InsertElement(txn, 1, storedParagraph("two", "Two."))
	})
	kept := keptBlocksOf(fragment, ServedSchema())
	if kept[0] == nil || kept[1] == nil {
		t.Fatalf("two plain paragraphs are kept as %v", kept)
	}
	for name, read := range map[string]func() (ValidDocument, error){
		"blocks of another schema": func() (ValidDocument, error) { return ReadUnsharedKeeping(fragment, Schema{}, kept) },
		"a list that is too short": func() (ValidDocument, error) { return ReadUnsharedKeeping(fragment, ServedSchema(), kept[:1]) },
	} {
		valid, err := read()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if valid.Node().Children[0] == kept[0] {
			t.Errorf("%s: the read took a kept block", name)
		}
	}
	for index, block := range keptBlocksOf(fragment, Schema{}) {
		if block != nil {
			t.Errorf("block %d is kept under a schema that the process does not serve", index)
		}
	}
}

func TestANodeSharesTheWordsThatItsDocumentHoldsInOnePiece(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	whole, pieces := storedParagraph("whole", "Words in one piece."), storedParagraph("pieces", "Words in pieces.")
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, 0, whole)
		fragment.InsertElement(txn, 1, pieces)
	})
	doc.Transact(func(txn *crdt.Transaction) { pieces.Children()[0].(*crdt.YXmlText).Insert(txn, 9, "several ", nil) })
	kept := keptBlocksOf(fragment, ServedSchema())
	if text := kept[1].Children[0].Text; text != "Words in several pieces." {
		t.Errorf("a text of several pieces reads %q", text)
	}
	text := kept[0].Children[0].Text
	item := yTextStart(whole.Children()[0].(*crdt.YXmlText))
	held := item.Content.(*crdt.ContentString).Str
	if text != held {
		t.Fatalf("the text reads %q, and the document holds %q", text, held)
	}
	if unsafe.StringData(text) != unsafe.StringData(held) {
		t.Error("the text is a copy of the words that the document holds, want the same words")
	}
}
