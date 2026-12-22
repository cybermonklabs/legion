package decisionread

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// The decisions read compares a typed block's own words across versions (ownWords): an ask's
// question and options, and a decision rendered alone. A block holding the titled paragraph
// (pmdoctest.TitledParagraph), read from its stored version, has the words its version stores,
// which read back holding the paragraph.
func TestABlocksOwnWordsHoldItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	const options = "- Yes: Now.\n- No: Later.\n"
	const decision = ":::decision{#d1 replaced=\"false\"}\n" + pmdoctest.TitledParagraph + "\n:::\n"
	for _, row := range []struct {
		name, stored, words string
	}{
		{"an ask", ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\n" + pmdoctest.TitledParagraph + "\n\n" + options + ":::\n", pmdoctest.TitledParagraph + "\n\n" + options},
		{"a decision", decision, decision},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.ParseRendering(row.stored)
			if err != nil {
				t.Fatal(err)
			}
			words, err := ownWords(tree.Children[0])
			if err != nil || words != row.words {
				t.Fatalf("the block's own words are %q, %v, want %q", words, err, row.words)
			}
			pmdoctest.RequireReadsBackHolding(t, "block's own words", words, pmdoctest.TitledParagraphTree())
		})
	}
}
