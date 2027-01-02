//go:build testhooks

package pmdoc

import (
	"slices"
	"testing"
)

func TestTypedAttributesRenderInDeclarationOrder(t *testing.T) {
	declared := BlockAttributes{
		{Name: "zeta", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Default: "z"}},
		{Name: "alpha", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Default: "a"}},
		{Name: "mid", BlockAttributeSchema: BlockAttributeSchema{
			Kind: BlockAttributeEnum, Choices: []string{"one", "two"}, Default: "one",
		}},
	}
	useTestBlockSchema(t, BlockSchema{
		Version: servedManifest().schema.Version,
		Nodes:   servedManifest().schema.Nodes,
		Marks:   servedManifest().schema.Marks,
		Types: append(slices.Clone(servedManifest().schema.Types),
			BlockTypeSchema{Name: "ordered", Content: BlockContentParagraphs, Render: "host", Attributes: declared},
		),
	})

	SetBlockIDGenerator(func() string { return "b-2" })
	t.Cleanup(func() { SetBlockIDGenerator(nil) })

	doc := &Node{Type: "doc", Children: []*Node{{
		Type:  "ordered",
		Attrs: Attrs{BlockID: Some("b-1"), Block: BlockValues{"zeta": "z", "alpha": "a", "mid": "two"}},
		Children: []*Node{{
			Type:     "paragraph",
			Attrs:    Attrs{BlockID: Some("b-2")},
			Children: []*Node{{Type: "text", Text: "Body text."}},
		}},
	}}}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render the ordered block: %v", err)
	}
	const want = ":::ordered{#b-1 zeta=\"z\" alpha=\"a\" mid=\"two\"}\nBody text.\n:::\n"
	if rendered != want {
		t.Fatalf("Render() = %q, want %q (the order the type declares)", rendered, want)
	}

	read, err := Parse(rendered)
	if err != nil {
		t.Fatalf("parse the rendered block: %v", err)
	}
	if !read.EqualWithBlockIDs(doc) {
		readJSON, _ := read.JSON()
		docJSON, _ := doc.JSON()
		t.Fatalf("round-tripped tree = %s, want %s", readJSON, docJSON)
	}
}
