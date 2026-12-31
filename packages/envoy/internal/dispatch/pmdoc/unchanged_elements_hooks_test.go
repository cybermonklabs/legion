//go:build testhooks

package pmdoc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func tableOf(t *testing.T, rows, columns int) *Node {
	t.Helper()
	var markdown strings.Builder
	markdown.WriteString("Intro.\n\n" + strings.Repeat("| head ", columns) + "|\n" + strings.Repeat("| --- ", columns) + "|\n")
	for row := range rows {
		for column := range columns {
			fmt.Fprintf(&markdown, "| r%dc%d **bold** `code` ", row, column)
		}
		markdown.WriteString("|\n")
	}
	markdown.WriteString("\nAfter.\n")
	tree, err := Parse(markdown.String())
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// harmedParagraphs are what the paragraph at path is before an edit elsewhere: as it was written,
// emptied, which the reader still calls exact, and of two texts, which it calls inexact.
var harmedParagraphs = map[string]func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node, path ...int){
	"its written text": func(*testing.T, *crdt.Doc, *crdt.YXmlFragment, *Node, ...int) {},
	"an emptied text": func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node, path ...int) {
		t.Helper()
		nodeAtPath(tree, path).Children = nil
		writeUpdate(t, doc, fragment, tree)
		requireInexact(t, fragment, false)
	},
	"two texts": func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, _ *Node, path ...int) {
		t.Helper()
		tearStored(t, doc, fragment, path)
		requireInexact(t, fragment, true)
	},
}

func requireInexact(t *testing.T, fragment *crdt.YXmlFragment, want bool) {
	t.Helper()
	if valid, err := ReadUnshared(fragment); err != nil || (len(valid.inexact.nodes) > 0) != want {
		t.Fatalf("the read ends with %v, want it to call a node inexact: %t", err, want)
	}
}

func childrenListedBy(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, edit func(doc *Node)) uint64 {
	t.Helper()
	before, err := ReadUnshared(fragment)
	if err != nil {
		t.Fatal(err)
	}
	edited := cloneNode(before.Node())
	edit(edited)
	want, err := ValidateDocument(edited, "a test's edit")
	if err != nil {
		t.Fatal(err)
	}
	runs := (&RenderedDocument{Tree: before.Node()}).RunsTo(edited)
	from := UpdateWork()
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return UpdateEditedDocument(txn, fragment, before, runs, want, before.Node())
	}); err != nil {
		t.Fatal(err)
	}
	listed := UpdateWork() - from
	requireUpdateReadBack(t, fragment, edited)
	return listed
}

//nolint:paralleltest // it counts the children that the writes of the whole process list (UpdateWork).
func TestAnEditOfOneCellListsTheOtherRowsAndNotTheirCells(t *testing.T) {
	const short, long, listsOfTheTable = 186, 787, 6
	for name, harm := range harmedParagraphs {
		for _, columns := range []int{2, 8} {
			listed := func(rows int) uint64 {
				tree := tableOf(t, rows, columns)
				doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
				harm(t, doc, fragment, tree, 1, 1, 0, 0)
				return childrenListedBy(t, doc, fragment, func(doc *Node) {
					row := doc.Children[1].Children[rows]
					row.Children[columns-1].Children[0].Children = []*Node{{Type: "text", Text: "changed"}}
				})
			}
			if grown := listed(long) - listed(short); grown > listsOfTheTable*(long-short) {
				t.Errorf("%d columns, a cell with %s: %d more rows made the write list %d more children, want at most %d a row",
					columns, name, long-short, grown, listsOfTheTable)
			}
		}
	}
}

//nolint:paralleltest // it counts the children that the writes of the whole process list (UpdateWork).
func TestAnEditOfOneBlockListsNothingInTheOthers(t *testing.T) {
	for name, harm := range harmedParagraphs {
		listed := func(items int) uint64 {
			tree, err := Parse("Intro.\n\n" + strings.Repeat("- an item\n", items) + "\nAfter.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
			harm(t, doc, fragment, tree, 0)
			return childrenListedBy(t, doc, fragment, func(doc *Node) {
				doc.Children[2].Children = []*Node{{Type: "text", Text: "changed"}}
			})
		}
		if short, long := listed(5), listed(500); long != short {
			t.Errorf("a block with %s: beside a list of 500 items the write lists %d children, beside one of 5 items %d", name, long, short)
		}
	}
}

// A page can store many empty texts in one line. The write compares that line with its new one
// once, however many changed lines below it are taken from the document's end.
//
//nolint:paralleltest // it counts the children that the writes of the whole process list (UpdateWork).
func TestALineOfManyEmptyTextsIsNotListedAgainForEachChangedLineBelowIt(t *testing.T) {
	const few, many, below, listsOfTheLine = 10, 1010, 50, 5
	listed := func(empties int) uint64 {
		lines := [][]string{append([]string{"First."}, make([]string, empties)...)}
		want := &Node{Type: "doc", Children: []*Node{paragraphOf(plainText("Changed."))}}
		for range below {
			lines = append(lines, []string{"Words.", "\n", "old"})
			want.Children = append(want.Children, paragraphOf(plainText("Words."), &Node{Type: "hardbreak"}, plainText("new")))
		}
		doc, fragment := storedLines(t, lines...)
		from := UpdateWork()
		writeUpdate(t, doc, fragment, want)
		return UpdateWork() - from
	}
	if grown := listed(many) - listed(few); grown > listsOfTheLine*(many-few) {
		t.Errorf("%d more empty texts in a line above %d changed ones made the write list %d more children, want at most %d for each",
			many-few, below, grown, listsOfTheLine)
	}
}
