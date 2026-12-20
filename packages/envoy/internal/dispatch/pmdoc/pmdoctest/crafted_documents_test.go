package pmdoctest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The crafted documents stand at the sizes the Job rows rely on: the 300-node paragraph's document at
// 6,532 bytes of first choice; 47 copies of the paragraph at 306,721 bytes of first choice, whose
// stored spelling is within the element bound a write is held to (pmdoc.MeasureDocument, as docs'
// weigh measures the rendering it stores); and the near-bound documents and the paragraph of 1,000
// titled links within a few KiB under the byte bound, a blank empty code block first in the
// near-bound ones.
func TestTheCraftedDocumentsStandAtTheirSizes(t *testing.T) {
	t.Parallel()
	if size := len(FirstChoice(t, CraftedDocument())); size != 6_532 {
		t.Errorf("the crafted paragraph's document is %d bytes at its first choice, want 6,532", size)
	}
	if size := len(FirstChoice(t, CopiesDocument(47))); size != 306_721 {
		t.Errorf("47 copies are %d bytes at their first choice, want 306,721", size)
	}
	spelling, err := pmdoc.Form{}.Spell(CopiesDocument(47))
	if err != nil {
		t.Fatal(err)
	}
	if size := pmdoc.MeasureDocument(spelling.Markdown); size.TooHeavy() {
		t.Errorf("47 copies: their stored spelling makes %d elements (counted %v), past the bound of %d", size.Elements, size.Counted, pmdoc.MaxDocumentElements)
	}
	nearBound := func(name string, doc *pmdoc.Node) {
		t.Helper()
		if size := len(FirstChoice(t, doc)); size > pmdoc.MaxDocumentBytes || size <= pmdoc.MaxDocumentBytes-8*1024 {
			t.Errorf("%s: %d bytes at its first choice, want within 8 KiB under %d", name, size, pmdoc.MaxDocumentBytes)
		}
	}
	for _, crafted := range []int{25, 40} {
		doc := NearBoundDocument(t, crafted)
		paragraphs := 0
		for _, block := range doc.Children {
			if block.Type == "paragraph" && len(block.Children) == 601 {
				paragraphs++
			}
		}
		if doc.Children[0].Type != "bullet_list" || paragraphs != crafted {
			t.Errorf("near the bound with %d crafted: opens with %s and holds %d crafted paragraphs", crafted, doc.Children[0].Type, paragraphs)
		}
		nearBound("near the bound", doc)
	}
	links := TitledLinksDocument(t)
	if titled := len(links.Children[0].Children) / 2; titled != 1000 {
		t.Errorf("the titled links' paragraph holds %d links, want 1,000", titled)
	}
	nearBound("the titled links", links)
}
