package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The refs callers of pmdoc's renderer (docs' rendererCallerTable) each render again a stored
// version, or a block cut from one, that holds the titled paragraph (pmdoctest.TitledParagraph),
// whose title markdown spells only with character references.

// The block index cuts a version's blocks from its rendering (versionBlockOffsets): a version
// holding a crafted paragraph renders as stored, and its paragraph's offsets cut the bytes stored
// for it.
func TestAVersionsBlockOffsetsCutACraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	stored := "Plan.\n\n" + pmdoctest.TitledParagraph + "\n"
	rendered, offsets, read := versionBlockOffsets(versions.Stored{Text: stored})
	if !read || rendered != stored {
		t.Fatalf("the version renders as %q (read %t), want it as stored, %q", rendered, read, stored)
	}
	if len(offsets) != 2 || rendered[offsets[1].From:offsets[1].To] != pmdoctest.TitledParagraph {
		t.Fatalf("the version's offsets are %+v, want the second to cut the crafted paragraph %q", offsets, pmdoctest.TitledParagraph)
	}
}

// A fragment cut from a version and read alone is rendered again before it is compared
// (pmdoc.FragmentReadsAs, which renders through pmdoc.RenderingOf): a crafted paragraph renders
// again as stored, so it reads as itself.
func TestACraftedFragmentRenderedAgainIsItsStoredBytes(t *testing.T) {
	t.Parallel()
	fragment := pmdoctest.TitledParagraph + "\n"
	again, read, err := pmdoc.RenderingOf(fragment)
	if !read || err != nil || again != fragment {
		t.Fatalf("the fragment renders again as %q (read %t, %v), want it as stored, %q", again, read, err, fragment)
	}
	pmdoctest.RequireReadsBackAs(t, "fragment rendered again", again, pmdoctest.TitledParagraphTree())
	if !pmdoc.FragmentReadsAs(fragment, fragment) {
		t.Fatalf("the fragment %q does not read as itself", fragment)
	}
}

// A decision's words, which a Keep sums, are the decision rendered alone (DecisionWords): a
// decision holding a crafted paragraph, read from its stored version, has its stored words.
func TestADecisionsWordsHoldItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	stored := ":::decision{#d1 replaced=\"false\"}\n" + pmdoctest.TitledParagraph + "\n:::\n"
	tree, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatal(err)
	}
	words, err := DecisionWords(tree.Children[0])
	if err != nil || words != stored {
		t.Fatalf("the decision's words are %q, %v, want its stored text, %q", words, err, stored)
	}
	pmdoctest.RequireReadsBackHolding(t, "decision's words", words, pmdoctest.TitledParagraphTree())
}
