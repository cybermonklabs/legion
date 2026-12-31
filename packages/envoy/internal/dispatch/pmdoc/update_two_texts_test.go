package pmdoc

import (
	"bytes"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// storedStrongTexts is a document of one paragraph that holds each of words in a Yjs text of its
// own, all of them strong.
func storedStrongTexts(t *testing.T, words ...string) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, 0, paragraph)
		for at, word := range words {
			text := crdt.NewYXmlText()
			paragraph.InsertText(txn, at, text)
			text.Insert(txn, 0, word, crdt.Attributes{"strong": map[string]any{}})
		}
	})
	return doc, fragment
}

func TestAWordDeletedWhileMarksComeOffALineOfTwoTextsStaysDeleted(t *testing.T) {
	t.Parallel()
	doc, fragment := storedStrongTexts(t, "Bob.", "Alice.")
	page := crdt.New(crdt.WithClientID(9))
	if err := crdt.ApplyUpdateV1(page, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	before := page.StateVector()
	second := page.GetXmlFragment("prosemirror").Children()[0].(*crdt.YXmlElement).Children()[1].(*crdt.YXmlText)
	page.Transact(func(txn *crdt.Transaction) { second.Delete(txn, 0, second.Len()) })
	deleted := crdt.EncodeStateAsUpdateV1(page, before)

	writeUpdate(t, doc, fragment, &Node{Type: "doc", Children: []*Node{paragraphOf(plainText("Bob.Alice."))}})
	if err := crdt.ApplyUpdateV1(doc, deleted, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := linesOf(t, fragment), [][]string{{"Bob.", ""}}; !equalLines(got, want) {
		t.Errorf("with the page's deletion the document holds %q, want %q", got, want)
	}
	read, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	if words := read.Children[0].Children; len(words) != 1 || len(words[0].Marks) != 0 {
		t.Errorf("the line reads as %+v, want one text with no mark", words)
	}
}

func TestALineOfTwoTextsIsWrittenWithNoChange(t *testing.T) {
	t.Parallel()
	doc, fragment := storedStrongTexts(t, "Bob.", "Alice.")
	read, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	before := crdt.EncodeStateAsUpdateV1(doc, nil)
	writeUpdate(t, doc, fragment, read)
	if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
		t.Errorf("Update of the unchanged document changed it to %q", linesOf(t, fragment))
	}
}
