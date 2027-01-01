package pmdoc

import (
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestTheReadAfterAWriteMakesOnlyTheNodesOnItsPath(t *testing.T) {
	t.Parallel()
	const markdown = "First.\n\n- a\n- b\n  - b1\n  - b2\n- c\n\n| A | B |\n| --- | --- |\n| a1 | b1 |\n| a2 | b2 |\n| a3 | b3 |\n\n> Quoted.\n>\n> More.\n\nLast.\n"
	reword := func(path ...int) func(*Node) {
		return func(doc *Node) { nodeAtPath(doc, path).Children = []*Node{{Type: "text", Text: "changed"}} }
	}
	for _, test := range []struct {
		name string
		edit func(doc *Node)
		made []string
	}{
		{"a reworded paragraph", reword(0), []string{"doc", "paragraph", "text"}},
		{"a reworded item of a nested list", reword(1, 1, 1, 0, 0), []string{"doc", "bullet_list", "list_item", "bullet_list", "list_item", "paragraph", "text"}},
		{"a reworded cell", reword(2, 2, 1, 0), []string{"doc", "table", "table_row", "table_cell", "paragraph", "text"}},
		{"a deleted row", func(doc *Node) {
			doc.Children[2].Children = slices.Delete(doc.Children[2].Children, 1, 2)
		}, []string{"doc", "table"}},
		{"an added paragraph", func(doc *Node) {
			added := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Added."}}}
			doc.Children = slices.Insert(doc.Children, 1, added)
			EnsureBlockIDs(doc)
		}, []string{"doc", "paragraph", "text"}},
		{"another id for a block that holds others", func(doc *Node) {
			doc.Children[3].SetID("renamed")
		}, []string{"doc", "blockquote"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := ParseWithBlockIDs(markdown, counterBlockIDs())
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
			before, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			held := map[*Node]bool{}
			Walk(before.Node(), func(node *Node) bool {
				held[node] = true
				return true
			})
			stood := cloneNode(before.Node())
			edited := cloneNode(before.Node())
			test.edit(edited)
			want, err := ValidateDocument(edited, "a test's edit")
			if err != nil {
				t.Fatal(err)
			}
			var written ValidDocument
			runs := (&RenderedDocument{Tree: before.Node()}).RunsTo(edited)
			if err := doc.TransactE(func(txn *crdt.Transaction) (err error) {
				written, err = UpdateEditedDocument(txn, fragment, before, runs, want, before.Node())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !written.Node().EqualWithBlockIDs(edited) {
				t.Errorf("the write answers another document than it wrote")
			}
			if !before.Node().EqualWithBlockIDs(stood) {
				t.Errorf("the write changed the document that it started from")
			}
			var made []string
			Walk(written.Node(), func(node *Node) bool {
				if !held[node] {
					made = append(made, node.Type)
				}
				return true
			})
			if !slices.Equal(made, test.made) {
				t.Errorf("the read made %v, want %v", made, test.made)
			}
		})
	}
}
