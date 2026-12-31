package pmdoc

import (
	"bytes"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func paragraphOf(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }

func plainText(text string) *Node { return &Node{Type: "text", Text: text} }

// storedLines is a document of one paragraph for each of lines, the parts of a line each in a Yjs
// text of its own: "" is a text that holds nothing, and "\n" is a line break and no text.
func storedLines(t *testing.T, lines ...[]string) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		for index, line := range lines {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, index, paragraph)
			for at, part := range line {
				if part == "\n" {
					paragraph.InsertElement(txn, at, crdt.NewYXmlElement("hardbreak"))
					continue
				}
				text := crdt.NewYXmlText()
				paragraph.InsertText(txn, at, text)
				text.Insert(txn, 0, part, nil)
			}
		}
	})
	return doc, fragment
}

// linesOf reads doc's paragraphs as storedLines takes them.
func linesOf(t *testing.T, fragment *crdt.YXmlFragment) [][]string {
	t.Helper()
	var lines [][]string
	for _, child := range fragment.Children() {
		line := []string{}
		for _, part := range child.(*crdt.YXmlElement).Children() {
			if text, ok := part.(*crdt.YXmlText); ok {
				line = append(line, TextInTransaction(text))
			} else {
				line = append(line, "\n")
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func equalLines(got, want [][]string) bool { return slices.EqualFunc(got, want, slices.Equal) }

// typedInto is the update of a page that holds doc as it is now and types words into the first text
// of the paragraph at index line.
func typedInto(t *testing.T, doc *crdt.Doc, line int, words string) []byte {
	t.Helper()
	page := crdt.New(crdt.WithClientID(9))
	if err := crdt.ApplyUpdateV1(page, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	before := page.StateVector()
	paragraph := page.GetXmlFragment("prosemirror").Children()[line].(*crdt.YXmlElement)
	for _, part := range paragraph.Children() {
		if text, ok := part.(*crdt.YXmlText); ok {
			page.Transact(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), words, nil) })
			return crdt.EncodeStateAsUpdateV1(page, before)
		}
	}
	t.Fatalf("paragraph %d holds no text", line)
	return nil
}

func TestWordsTypedIntoAnEmptiedLineStayInItBesideAnEdit(t *testing.T) {
	t.Parallel()
	above, below := paragraphOf(plainText("Above.")), paragraphOf(plainText("Below."))
	hardBreak := &Node{Type: "hardbreak"}
	for _, test := range []struct {
		name  string
		start []string
		want  []*Node
		lines [][]string
	}{
		{"the document is written as it is", []string{""}, []*Node{above, paragraphOf(), below}, [][]string{{"Above."}, {"XYZ"}, {"Below."}}},
		{"the line above is changed", []string{""}, []*Node{paragraphOf(plainText("Changed.")), paragraphOf(), below}, [][]string{{"Changed."}, {"XYZ"}, {"Below."}}},
		{"a line is added before it", []string{""}, []*Node{above, paragraphOf(plainText("New.")), paragraphOf(), below}, [][]string{{"Above."}, {"New."}, {"XYZ"}, {"Below."}}},
		{"a line is added at the top", []string{""}, []*Node{paragraphOf(plainText("New.")), above, paragraphOf(), below}, [][]string{{"New."}, {"Above."}, {"XYZ"}, {"Below."}}},
		{"the line above is deleted", []string{""}, []*Node{paragraphOf(), below}, [][]string{{"XYZ"}, {"Below."}}},
		{"the line below is deleted", []string{""}, []*Node{above, paragraphOf()}, [][]string{{"Above."}, {"XYZ"}}},
		{"words are written into it", []string{""}, []*Node{above, paragraphOf(plainText("New.")), below}, [][]string{{"Above."}, {"New.XYZ"}, {"Below."}}},
		{"a line break is written into it", []string{""}, []*Node{above, paragraphOf(hardBreak), below}, [][]string{{"Above."}, {"XYZ", "\n"}, {"Below."}}},
		{"the line above changes, and it ends with a line break", []string{"\n", ""}, []*Node{paragraphOf(plainText("Changed.")), paragraphOf(hardBreak), below}, [][]string{{"Changed."}, {"\n", "XYZ"}, {"Below."}}},
		{"its line break is deleted", []string{"\n", ""}, []*Node{above, paragraphOf(), below}, [][]string{{"Above."}, {"XYZ"}, {"Below."}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc, fragment := storedLines(t, []string{"Above."}, test.start, []string{"Below."})
			typed := typedInto(t, doc, 1, "XYZ")
			writeUpdate(t, doc, fragment, &Node{Type: "doc", Children: test.want})
			if err := crdt.ApplyUpdateV1(doc, typed, nil); err != nil {
				t.Fatal(err)
			}
			if got := linesOf(t, fragment); !equalLines(got, test.lines) {
				t.Errorf("with the page's words the document holds %q, want %q", got, test.lines)
			}
		})
	}
}

func TestADocumentWithEmptyTextsIsWrittenWithNoChange(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		line []string
	}{
		{"an emptied line", []string{""}},
		{"behind a line break", []string{"Words.", "\n", ""}},
		{"before a line break", []string{"", "\n", "Words."}},
		{"between two line breaks", []string{"\n", "", "\n"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc, fragment := storedLines(t, []string{"Above."}, test.line)
			read, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			if read.inexact.found != 0 {
				t.Errorf("ReadUnshared calls %d parts inexact, so each edit of the document compares this line and all around it", read.inexact.found)
			}
			before := crdt.EncodeStateAsUpdateV1(doc, nil)
			writeUpdate(t, doc, fragment, read.Node())
			if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
				t.Errorf("Update of the unchanged document changed it to %q", linesOf(t, fragment))
			}
		})
	}
}
