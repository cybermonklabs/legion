package pmdoc

import (
	"errors"
	"fmt"
	"testing"
)

// A delete of a top-level block that keeps blocks an earlier operation of the batch wrote puts
// every kept block where the deleted one stood, each a top-level block of the new document, so
// each is held to the schema: a list kept as a shell holds what its kept item held, here a quote,
// which a bullet list cannot hold as an item. Keeping that shell alone, or the shell and the last
// paragraph, refuses alike; keeping the paragraph alone answers a document of that paragraph.
func TestADeleteValidatesEveryBlockItKeeps(t *testing.T) {
	t.Parallel()
	minted := 0
	doc, err := ParseWithBlockIDs("> - p\n>\n>   > q\n>\n> x\n>\n> r2\n", func() string {
		minted++
		return fmt.Sprintf("kept%d", minted)
	})
	if err != nil {
		t.Fatal(err)
	}
	quote := doc.Children[0]
	inner := quote.Children[0].Children[0].Children[1]
	last := quote.Children[2]
	// heldWithout is every id under the quote but those of skip and all they hold: the ids a
	// delete of the quote removes where an earlier operation wrote the blocks skip names.
	heldWithout := func(skip ...*Node) map[string]struct{} {
		held := map[string]struct{}{}
		var collect func(*Node)
		collect = func(node *Node) {
			for _, skipped := range skip {
				if node == skipped {
					return
				}
			}
			if id := node.ID(); id != "" {
				held[id] = struct{}{}
			}
			for _, child := range node.Children {
				collect(child)
			}
		}
		collect(quote)
		return held
	}
	valid, err := ValidateDocument(doc, "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		kept []*Node
		fits bool
	}{
		{"the list shell and the last paragraph", []*Node{inner, last}, false},
		{"the list shell alone", []*Node{inner}, false},
		{"the last paragraph alone", []*Node{last}, true},
	} {
		out, err := valid.DeleteBlockKeeping(quote.ID(), heldWithout(row.kept...))
		if !row.fits {
			if !errors.Is(err, ErrKeptBlocksDoNotFit) || out != nil {
				t.Errorf("keeping %s answers %v (tree %v); want ErrKeptBlocksDoNotFit and no tree", row.name, err, out)
			}
			continue
		}
		if err != nil || out == nil || out.Validate() != nil || len(out.Children) != 1 || out.Children[0].Type != "paragraph" {
			t.Errorf("keeping %s answers %v (tree %v); want the paragraph alone", row.name, err, out)
		}
	}
}

// RetypeBlock over a plain tree, which its caller has validated none of, holds the whole result
// to the schema, as SetBlockAttributes and SetBlockBody over a plain tree do: a block the retype
// leaves alone that breaks the schema refuses it.
func TestAPlainRetypeValidatesTheWholeDocument(t *testing.T) {
	t.Parallel()
	doc := document(
		&Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("pa")}, Children: []*Node{textOf("a")}},
		&Node{Type: "bullet_list", Attrs: Attrs{BlockID: Some("pl")}, Children: []*Node{paragraphOf(textOf("b"))}},
	)
	if doc.Validate() == nil {
		t.Fatal("the bullet list holding a paragraph validates; the test needs a block outside the schema")
	}
	if out, err := RetypeBlock(doc, "pa", "callout", map[string]any{"kind": "note"}); !errors.Is(err, ErrSchema) || out != nil {
		t.Errorf("retyping beside a block outside the schema answers %v (tree %v); want ErrSchema", err, out)
	}
	valid := document(
		&Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("pa")}, Children: []*Node{textOf("a")}},
		paragraphOf(textOf("b")),
	)
	if out, err := RetypeBlock(valid, "pa", "callout", map[string]any{"kind": "note"}); err != nil || out.Children[0].Type != "callout" {
		t.Errorf("retyping a paragraph of a valid document answers %v (tree %v); want a callout", err, out)
	}
}
