package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The refs callers of pmdoc's renderer (docs' rendererCallerTable) each render again a stored
// version, or a block cut from one, that holds a crafted paragraph: a link whose title holds a
// blank line, which markdown spells only with character references. A render at the title's first
// choice, or as the release before wrote it (pmdoc.BaseBytes), writes its line feeds raw, and the
// blank line then ends the paragraph, so the text reads back as another tree.

// craftedStoredParagraph is the crafted paragraph as a write stores it, at a rung its writer lists.
const craftedStoredParagraph = "see [x](https://u.test \"a&#10;&#10;b\")"

// craftedParagraphNode is the tree craftedStoredParagraph is written from.
func craftedParagraphNode() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "see "},
		{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some("a\n\nb")}}}}},
	}}
}

// The block index cuts a version's blocks from its rendering (versionBlockOffsets): a version
// holding a crafted paragraph renders as stored, and its paragraph's offsets cut the bytes stored
// for it.
func TestAVersionsBlockOffsetsCutACraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	stored := "Plan.\n\n" + craftedStoredParagraph + "\n"
	rendered, offsets, read := versionBlockOffsets(stored)
	if !read || rendered != stored {
		t.Fatalf("the version renders as %q (read %t), want it as stored, %q", rendered, read, stored)
	}
	if len(offsets) != 2 || rendered[offsets[1].From:offsets[1].To] != craftedStoredParagraph {
		t.Fatalf("the version's offsets are %+v, want the second to cut the crafted paragraph %q", offsets, craftedStoredParagraph)
	}
}

// A fragment cut from a version and read alone is rendered again before it is compared
// (renderedAgain, FragmentReadsAs): a crafted paragraph renders again as stored, so it reads as
// itself.
func TestACraftedFragmentRenderedAgainIsItsStoredBytes(t *testing.T) {
	t.Parallel()
	fragment := craftedStoredParagraph + "\n"
	again, read := renderedAgain(fragment)
	if !read || again != fragment {
		t.Fatalf("the fragment renders again as %q (read %t), want it as stored, %q", again, read, fragment)
	}
	back, err := pmdoc.ParseRendering(again)
	if err != nil || !back.Equal(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{craftedParagraphNode()}}) {
		t.Fatalf("the fragment rendered again reads back otherwise than the crafted paragraph (%v)", err)
	}
}

// A decision's words, which a Keep sums, are the decision rendered alone (DecisionWords): a
// decision holding a crafted paragraph, read from its stored version, has its stored words.
func TestADecisionsWordsHoldItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	stored := ":::decision{#d1 replaced=\"false\"}\n" + craftedStoredParagraph + "\n:::\n"
	tree, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatal(err)
	}
	words, err := DecisionWords(tree.Children[0])
	if err != nil || words != stored {
		t.Fatalf("the decision's words are %q, %v, want its stored text, %q", words, err, stored)
	}
	back, err := pmdoc.ParseRendering(words)
	if err != nil || len(back.Children) != 1 || len(back.Children[0].Children) != 1 || !back.Children[0].Children[0].Equal(craftedParagraphNode()) {
		t.Fatalf("the decision's words read back otherwise than a decision holding the crafted paragraph (%v)", err)
	}
}
