package graphcensus

import "testing"

// The graph census replay places a version's blocks from its rendering (placeVersion): a version
// holding a crafted paragraph, a link whose title holds a blank line that markdown spells only with
// character references, renders as stored, and the paragraph's block is placed at the bytes stored
// for it. A render at the title's first choice, or as the release before wrote it
// (pmdoc.BaseBytes), writes its line feeds raw, and the blank line then ends the paragraph.
func TestTheReplayPlacesAVersionHoldingACraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	const paragraph = "see [x](https://u.test \"a&#10;&#10;b\")"
	stored := "Plan.\n\n" + paragraph + "\n"
	placed := placeVersion("DOC-1", &stored)
	if placed == nil || placed.markdown != stored {
		t.Fatalf("the replay places the version as %+v, want its rendering as stored, %q", placed, stored)
	}
	if len(placed.blocks) != 2 || stored[placed.blocks[1].From:placed.blocks[1].To] != paragraph {
		t.Fatalf("the replay places the blocks %+v, want the second at the crafted paragraph's bytes %q", placed.blocks, paragraph)
	}
}
