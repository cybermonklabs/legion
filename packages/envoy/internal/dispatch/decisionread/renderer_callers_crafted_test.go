package decisionread

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// craftedStoredParagraph is a crafted paragraph as a write stores it: a link whose title holds a
// blank line, spelled with character references, at a rung its writer lists. A render at the
// title's first choice, or as the release before wrote it (pmdoc.BaseBytes), writes its line feeds
// raw, and the blank line then ends the paragraph.
const craftedStoredParagraph = "see [x](https://u.test \"a&#10;&#10;b\")"

// The decisions read compares a typed block's own words across versions (ownWords): an ask's
// question and options, and a decision rendered alone. A block holding a crafted paragraph, read
// from its stored version, has the words its version stores, which read back as the paragraph.
func TestABlocksOwnWordsHoldItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	const options = "- Yes: Now.\n- No: Later.\n"
	for _, row := range []struct {
		name, stored, words string
	}{
		{"an ask", ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\n" + craftedStoredParagraph + "\n\n" + options + ":::\n", craftedStoredParagraph + "\n\n" + options},
		{"a decision", ":::decision{#d1 replaced=\"false\"}\n" + craftedStoredParagraph + "\n:::\n", ":::decision{#d1 replaced=\"false\"}\n" + craftedStoredParagraph + "\n:::\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.ParseRendering(row.stored)
			if err != nil || !holdsLinkTitle(tree, "a\n\nb") {
				t.Fatalf("the stored block does not read as a link titled %q (%v)", "a\n\nb", err)
			}
			words, err := ownWords(tree.Children[0])
			if err != nil || words != row.words {
				t.Fatalf("the block's own words are %q, %v, want %q", words, err, row.words)
			}
			if back, err := pmdoc.ParseRendering(words); err != nil || !holdsLinkTitle(back, "a\n\nb") {
				t.Fatalf("the block's own words %q read back without the link title %q (%v)", words, "a\n\nb", err)
			}
		})
	}
}

// holdsLinkTitle reports whether tree holds a link whose title is title.
func holdsLinkTitle(tree *pmdoc.Node, title string) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			if link, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); ok && link.Title.Value() == title {
				held = true
			}
		}
		return !held
	})
	return held
}
