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

// A crafted document whose first choice passes pmdoc.MaxDocumentBytes by about 3 KiB, spelled within
// that room, stops at its work bound before its fit, which then reads no block beyond its first
// reading: the spelling stores a rendering within the room, naming the nodes the stop left in their
// nearest spelling with cause work-bound and those the fit took to their fallback with cause bound,
// and its tree is the parse of its bytes.
//
//nolint:paralleltest // pmdoc.FitSearchesAfterStopForTest counts every fit of the process.
func TestAPastBoundDocumentStopsItsSearchAndItsFitTogether(t *testing.T) {
	const past = 3 * 1024
	doc := PastBoundDocument(t, 40, past)
	if size := len(FirstChoice(t, doc)); size <= pmdoc.MaxDocumentBytes || size > pmdoc.MaxDocumentBytes+past {
		t.Fatalf("%d bytes at its first choice, want past %d by at most %d", size, pmdoc.MaxDocumentBytes, past)
	}
	searched := pmdoc.FitSearchesAfterStopForTest()
	spelling, err := pmdoc.Form{}.Within(pmdoc.MaxDocumentBytes).Spell(doc)
	if err != nil {
		t.Fatal(err)
	}
	causes := map[string]int{}
	for _, loss := range spelling.Losses {
		causes[loss.Cause]++
	}
	switch searched = pmdoc.FitSearchesAfterStopForTest() - searched; {
	case !spelling.Stopped || spelling.Work <= spelling.Bound:
		t.Fatalf("Stopped=%v Work=%d Bound=%d, want stopped past its bound", spelling.Stopped, spelling.Work, spelling.Bound)
	case searched != 0:
		t.Fatalf("the fit searched %d times after the stop, want none", searched)
	case causes[pmdoc.CauseWorkBound] == 0 || causes[pmdoc.CauseBound] == 0:
		t.Fatalf("losses by cause %v, want losses of the work bound and of the room's fit", causes)
	case !spelling.Fits || len(spelling.Markdown) > pmdoc.MaxDocumentBytes:
		t.Fatalf("Fits=%v with %d bytes, want a rendering within %d", spelling.Fits, len(spelling.Markdown), pmdoc.MaxDocumentBytes)
	}
	requireTreeIsTheWriteParse(t, spelling)
}

// A near-bound document's spelling, which the work bound stops, stores the tree its bytes parse to.
func TestANearBoundDocumentsStoppedTreeIsTheParseOfItsBytes(t *testing.T) {
	t.Parallel()
	spelling, err := pmdoc.Form{}.Spell(NearBoundDocument(t, 40))
	if err != nil {
		t.Fatal(err)
	}
	if !spelling.Stopped {
		t.Fatal("the near-bound document's spelling did not stop")
	}
	requireTreeIsTheWriteParse(t, spelling)
}

// requireTreeIsTheWriteParse fails unless spelling's tree is the write parse of its markdown
// (pmdoc.ParseForWrite), block for block, ids aside.
func requireTreeIsTheWriteParse(t *testing.T, spelling pmdoc.DocumentSpelling) {
	t.Helper()
	parsed, err := pmdoc.ParseForWrite(spelling.Markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(spelling.Tree.Children) != len(parsed.Children) {
		t.Fatalf("the tree holds %d blocks, its bytes parse to %d", len(spelling.Tree.Children), len(parsed.Children))
	}
	for index, block := range parsed.Children {
		if !spelling.Tree.Children[index].Equal(block) {
			t.Fatalf("block %d of the tree is not the parse of its bytes", index)
		}
	}
}
