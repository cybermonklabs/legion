//go:build testhooks

package reviewer

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// Under a manifest where poll, a copy of ask, waits on a person and ask does not, a text whose
// decision block is a poll block is shown with the part of the document around that block, as an
// ask block's text is, and an ask block under the same id is no decision block.
func TestTheDocumentShowsThePartAroundADecisionBlockOfAnotherWaitingType(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	before, after := strings.Repeat("b", 3*aroundLimit), strings.Repeat("a", 3*aroundLimit)
	block := ":::poll{#blk urgency=\"med\" multiple=\"false\"}\nWhich store?\n:::\n"
	document := Document{Name: "plan", Markdown: before + block + after, Holds: true, BlockID: "blk"}
	if around := document.around(); !strings.Contains(around, strings.Repeat("b", aroundLimit)+block) {
		t.Errorf("the part around the poll decision block blk does not hold the block with %d characters before it", aroundLimit)
	}
	asked := Document{Name: "plan", Markdown: before + strings.Replace(block, ":::poll", ":::ask", 1) + after, Holds: true, BlockID: "blk"}
	if at := asked.place(); at != -1 {
		t.Errorf("an ask block blk, which waits on nobody under this manifest, is the decision block at %d", at)
	}
}

// Under a manifest where ask and poll both wait on a person, ask first, a text's decision block is
// found whichever of the two types it is: an ask block alone, a poll block alone, and, where a poll
// block and an ask block both hold the id, the first in the document, in either order, as the
// settlement takes the first holder of an id, whatever order the manifest gives the types.
func TestTheDecisionBlockIsTheFirstInTheDocumentWhateverItsWaitingType(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BothWaitingSchema("poll"))
	if types := pmdoc.WaitingTypes(); !slices.Equal(types, []string{"ask", "poll"}) {
		t.Fatalf("the waiting types are %q, want ask before poll in the manifest", types)
	}
	const head = "# Plan\n\n"
	poll := ":::poll{#blk urgency=\"med\" multiple=\"false\"}\nWhich store?\n:::\n"
	ask := strings.Replace(poll, ":::poll", ":::ask", 1)
	for _, test := range []struct{ name, blocks string }{
		{name: "an ask block alone", blocks: ask},
		{name: "a poll block alone", blocks: poll},
		{name: "a poll block before an ask block", blocks: poll + "\n" + ask},
		{name: "an ask block before a poll block", blocks: ask + "\n" + poll},
	} {
		document := Document{Name: "plan", Markdown: head + test.blocks, BlockID: "blk"}
		if at := document.place(); at != len(head) {
			t.Errorf("%s: the decision block of blk is at %d, want the first block at %d", test.name, at, len(head))
		}
	}
}
