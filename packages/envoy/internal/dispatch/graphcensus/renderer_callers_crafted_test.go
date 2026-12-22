package graphcensus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// The graph census replay places a version's blocks from its rendering (placeVersion): a version
// holding the titled paragraph (pmdoctest.TitledParagraph), whose title markdown spells only with
// character references, renders as stored, and the paragraph's block is placed at the bytes stored
// for it.
func TestTheReplayPlacesAVersionHoldingACraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	stored := "Plan.\n\n" + pmdoctest.TitledParagraph + "\n"
	placed := placeVersion("DOC-1", &stored, 0)
	if placed == nil || placed.markdown != stored {
		t.Fatalf("the replay places the version as %+v, want its rendering as stored, %q", placed, stored)
	}
	if len(placed.blocks) != 2 || stored[placed.blocks[1].From:placed.blocks[1].To] != pmdoctest.TitledParagraph {
		t.Fatalf("the replay places the blocks %+v, want the second at the crafted paragraph's bytes %q", placed.blocks, pmdoctest.TitledParagraph)
	}
}
