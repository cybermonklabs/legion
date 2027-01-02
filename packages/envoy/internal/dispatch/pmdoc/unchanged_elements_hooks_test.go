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

func emptyStored(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree, node *Node) {
	t.Helper()
	node.Children = nil
	writeUpdate(t, doc, fragment, tree)
	if valid, err := ReadUnshared(fragment); err != nil || len(valid.inexact.nodes) == 0 {
		t.Fatalf("the emptied %s left no inexact node (%v)", node.Type, err)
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
	for _, emptied := range []bool{false, true} {
		for _, columns := range []int{2, 8} {
			listed := func(rows int) uint64 {
				tree := tableOf(t, rows, columns)
				doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
				if emptied {
					emptyStored(t, doc, fragment, tree, tree.Children[1].Children[1].Children[0].Children[0])
				}
				return childrenListedBy(t, doc, fragment, func(doc *Node) {
					row := doc.Children[1].Children[rows]
					row.Children[columns-1].Children[0].Children = []*Node{{Type: "text", Text: "changed"}}
				})
			}
			if grown := listed(long) - listed(short); grown > listsOfTheTable*(long-short) {
				t.Errorf("%d columns, a cell emptied %t: %d more rows made the write list %d more children, want at most %d a row",
					columns, emptied, long-short, grown, listsOfTheTable)
			}
		}
	}
}

//nolint:paralleltest // it counts the children that the writes of the whole process list (UpdateWork).
func TestAnEditOfOneBlockListsNothingInTheOthers(t *testing.T) {
	for _, emptied := range []bool{false, true} {
		listed := func(items int) uint64 {
			tree, err := Parse("Intro.\n\n" + strings.Repeat("- an item\n", items) + "\nAfter.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
			if emptied {
				emptyStored(t, doc, fragment, tree, tree.Children[0])
			}
			return childrenListedBy(t, doc, fragment, func(doc *Node) {
				doc.Children[2].Children = []*Node{{Type: "text", Text: "changed"}}
			})
		}
		if short, long := listed(5), listed(500); long != short {
			t.Errorf("a block emptied %t: beside a list of 500 items the write lists %d children, beside one of 5 items %d", emptied, long, short)
		}
	}
}
