package pmdoc

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestTheProofWriterKeepsEveryListItemWhereTheTreeHasIt(t *testing.T) {
	t.Parallel()
	rows := []struct{ name, markdown, written string }{
		{"an emptied sub-item holding a sublist, under an item with words, bullet", "- P\n  - - B\n", "* P\n  * * B\n"},
		{"an emptied sub-item holding a sublist, under an item with words, ordered", "1. P\n   1. 1. B\n", "1. P\n   1. 1. B\n"},
		{"an emptied sub-item holding a sublist, under an item with words, task", "- [ ] P\n  - - B\n", "* [ ] P\n  * * B\n"},
		{"an emptied sub-item holding a sublist, under an item with words, quoted", "> - P\n>   - - B\n", "> * P\n>   * * B\n"},
		{"an emptied sub-item holding a sublist, under an empty item, bullet", "- A\n- - - B\n", "* A\n* * * B\n"},
		{"an emptied sub-item holding a sublist, under an empty item, ordered", "1. A\n2. 1. 1. B\n", "1. A\n2. 1. 1. B\n"},
		{"an emptied sub-item holding a sublist, under an empty item, task", "- [ ] A\n- - - B\n", "* [ ] A\n* * * B\n"},
		{"an emptied sub-item holding a sublist, under an empty item, quoted", "> - A\n> - - - B\n", "> * A\n> * * * B\n"},
		{"empty item after an item with words, bullet", "- A\n-\n- C\n", ""},
		{"empty item after an item with words, ordered", "1. A\n2.\n3. C\n", ""},
		{"empty item after an item with words, task", "- [ ] A\n-\n- [ ] C\n", ""},
		{"empty item after an item with words, quoted", "> - A\n> -\n> - C\n", ""},
		{"empty last item, bullet", "- A\n-\n", ""},
		{"empty last item, ordered", "1. A\n2.\n", ""},
		{"empty last item, task", "- [ ] A\n-\n", ""},
		{"empty last item, quoted", "> - A\n> -\n", ""},
		{"empty first sub-item under an item with words, bullet", "- A\n\n  -\n", ""},
		{"empty first sub-item under an item with words, ordered", "1. A\n\n   1.\n", ""},
		{"empty first sub-item under an item with words, task", "- [ ] A\n\n  -\n", ""},
		{"empty first sub-item under an item with words, quoted", "> - A\n>\n>   -\n", ""},
		{"ordered sublist starting at 2 under an item with words", "- P\n\n  2. B\n", ""},
	}
	nodes := make([]*Node, len(rows))
	trees := make([]itemTree, len(rows))
	docs := make([]string, len(rows))
	for index, row := range rows {
		doc, err := ParseWithBlockIDs(row.markdown, counterBlockIDs())
		if err != nil {
			t.Fatalf("%s: ParseWithBlockIDs(%q): %v", row.name, row.markdown, err)
		}
		Walk(doc, func(node *Node) bool {
			switch core := node.Attrs.Core.(type) {
			case BulletListAttrs:
				core.Spread = Some(false)
				node.Attrs.Core = core
			case OrderedListAttrs:
				core.Spread = Some(false)
				node.Attrs.Core = core
			case ListItemAttrs:
				core.Spread = Some(false)
				node.Attrs.Core = core
			}
			return true
		})
		encoded, err := doc.JSON()
		if err != nil {
			t.Fatalf("%s: the JSON of %q's tree: %v", row.name, row.markdown, err)
		}
		nodes[index], trees[index], docs[index] = doc, itemTreeOf(doc), string(encoded)
	}
	writings := liveProofWritings(t, docs)
	readings := engineReadings(t, writings)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			want, markdown := trees[index], writings[index]
			if markdown == "" {
				t.Fatalf("the Proof editor writes %q's tree %s as nothing", row.markdown, want)
			}
			if back, err := Parse(markdown); err != nil {
				t.Errorf("the Proof editor writes %q's tree %s as %q, which Go does not read: %v", row.markdown, want, markdown, err)
			} else if got := itemTreeOf(back); !reflect.DeepEqual(got, want) {
				t.Errorf("the Proof editor writes %q's tree as %q, which Go reads back as\n\t%s\nwant\n\t%s", row.markdown, markdown, got, want)
			}
			if engine := readings[index]; engine == nil {
				t.Errorf("the Proof editor writes %q's tree %s as %q, which the engine does not read", row.markdown, want, markdown)
			} else if got := itemTreeOf(engine); !reflect.DeepEqual(got, want) {
				t.Errorf("the Proof editor writes %q's tree as %q, which the engine reads back as\n\t%s\nwant\n\t%s", row.markdown, markdown, got, want)
			}
			if row.written == "" {
				return
			}
			if markdown != row.written {
				t.Errorf("the Proof editor writes %q's tree as %q, want %q", row.markdown, markdown, row.written)
			}
			goWants := strings.ReplaceAll(row.written, "* ", "- ")
			if rendered, err := Render(nodes[index]); err != nil {
				t.Errorf("Go does not render %q's tree: %v", row.markdown, err)
			} else if rendered != goWants {
				t.Errorf("Go renders %q's tree as %q, want %q, the Proof editor's %q with `-` bullets", row.markdown, rendered, goWants, row.written)
			}
		})
	}
}

type itemTree struct {
	kind     string
	checked  any
	order    int
	text     string
	children []itemTree
}

func itemTreeOf(node *Node) itemTree {
	tree := itemTree{kind: node.Type, text: node.Text}
	switch node.Type {
	case "list_item":
		item, _ := node.Attrs.Core.(ListItemAttrs)
		if checked, held := item.Checked.Get(); held {
			tree.checked = checked
		}
	case "ordered_list":
		list, _ := node.Attrs.Core.(OrderedListAttrs)
		tree.order = IntOr(list.Order, 1)
	}
	for _, child := range node.Children {
		tree.children = append(tree.children, itemTreeOf(child))
	}
	return tree
}

func (tree itemTree) String() string {
	if tree.kind == "text" {
		return fmt.Sprintf("%q", tree.text)
	}
	var out strings.Builder
	out.WriteString(tree.kind)
	if tree.kind == "ordered_list" {
		fmt.Fprintf(&out, "[order=%d]", tree.order)
	}
	if tree.checked != nil {
		fmt.Fprintf(&out, "[checked=%v]", tree.checked)
	}
	if len(tree.children) > 0 {
		out.WriteByte('(')
		for index, child := range tree.children {
			if index > 0 {
				out.WriteString(", ")
			}
			out.WriteString(child.String())
		}
		out.WriteByte(')')
	}
	return out.String()
}
