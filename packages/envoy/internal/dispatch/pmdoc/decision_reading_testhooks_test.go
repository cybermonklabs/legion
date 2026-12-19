//go:build testhooks

package pmdoc

import (
	"strings"
	"testing"
)

// An attribute whose `markdown` field is false lives on the block's node alone: the renderer
// never writes it, and markdown that names it is read as if it did not. The rule is the field's,
// not a name's: the renderer used to leave out `invalid` by its name.
func TestAnAttributeMarkdownNeverCarriesIsNeitherWrittenNorRead(t *testing.T) {
	never := []string{"decided_by", "kept_by", "kept_text_sum"}
	doc, err := ParseForWrite(":::decision{#d1 uncertainty=\"low\"}\nWe ship on Friday.\n:::\n", nil)
	if err != nil {
		t.Fatalf("parse a decision: %v", err)
	}
	decision := doc.Children[0]
	for _, name := range never {
		decision.Attrs.Block[name] = "user:alice"
	}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render a decision holding the attributes markdown never carries: %v", err)
	}
	for _, name := range never {
		if strings.Contains(rendered, name) {
			t.Errorf("the decision renders as %q, which writes %s", rendered, name)
		}
	}
	if !strings.Contains(rendered, `uncertainty="low"`) {
		t.Errorf("the decision renders as %q, want its uncertainty written", rendered)
	}

	claimed := ":::decision{#d1 decided_by=\"user:mallory\" kept_by=\"user:mallory\" kept_text_sum=\"forged\"}\nWe ship on Friday.\n:::\n" +
		"\n:::ask{#a1 invalid=\"forged\"}\nWhich day?\n:::\n"
	parsed, err := ParseForWrite(claimed, nil)
	if err != nil {
		t.Fatalf("markdown naming attributes markdown never carries is refused: %v", err)
	}
	for _, name := range never {
		if value, held := parsed.Children[0].Attrs.Block[name]; held {
			t.Errorf("markdown claiming %s gives the decision %s = %#v, want none", name, name, value)
		}
	}
	if value, held := parsed.Children[1].Attrs.Block["invalid"]; held {
		t.Errorf("markdown claiming invalid gives the ask invalid = %#v, want none", value)
	}

	value := blockPointerTestSchema(BlockAttributes{
		{Name: "invalid", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Server: true}},
		{Name: "note", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Markdown: new(false)}},
	})
	useTestBlockSchema(t, value)
	claim, err := Parse(":::claim{#c1 invalid=\"kept\" note=\"dropped\"}\nA claim.\n:::\n")
	if err != nil {
		t.Fatalf("parse a claim: %v", err)
	}
	if got, held := claim.Children[0].Attrs.Block["note"]; held {
		t.Errorf("the claim's note = %#v, want it dropped since markdown never carries it", got)
	}
	claim.Children[0].Attrs.Block["note"] = "on the node"
	rendered, err = Render(claim)
	if err != nil {
		t.Fatalf("render a claim: %v", err)
	}
	if !strings.Contains(rendered, `invalid="kept"`) || strings.Contains(rendered, "note") {
		t.Errorf("the claim renders as %q, want invalid written, since markdown carries it, and note left out", rendered)
	}
}
