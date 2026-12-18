package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// Block reads drop only the mark at the whole text's start. Their source boundaries still
// separate the block from stand-in definitions and from the following block.
func TestBlockReadsRespectTheLeadingMarkPosition(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"\ufeff# Heading\n",
		"\ufeff\ufeff# Heading\n",
		"\ufeff- [x] Done.\n",
		"\ufeff---\ntitle: x\n---\n\nBody.\n",
		"\ufeff\x00 words\r\n\r\n# Heading\r\n",
		"\ufeff[^n]: Definition.\n\nCall[^n].\n",
	} {
		for _, first := range []bool{true, false} {
			t.Run(fmt.Sprintf("%q/first=%v", markdown, first), func(t *testing.T) {
				whole := markdown
				if !first {
					whole = "Intro.\n\n" + markdown
				}
				tree, err := ParseRendering(whole)
				if err != nil {
					t.Fatal(err)
				}
				want := tree.Children
				if !first {
					want = want[1:]
				}
				nodes, measure := readRenderingBlock(markdown, first, "")
				if measure.read != nil || !blocksAlone(nodes).Equal(blocksAlone(want)) {
					t.Fatalf("block read = %+v, %v; want the whole text's blocks %+v", nodes, measure.read, want)
				}
				atPlace, _, labels, err := readBlockAtItsPlace(markdown, first, "")
				if err != nil || !blocksAlone(atPlace).Equal(blocksAlone(want)) {
					t.Fatalf("narrowed read differs from the whole read: %v", err)
				}
				if got := sourceLabelsAt(markdown, first); !slices.Equal(got, labels) {
					t.Fatalf("source labels = %q, want %q", got, labels)
				}
				fragment, err := ParseRenderingFragment(markdown, first)
				if err != nil || !fragment.Equal(blocksAlone(want)) {
					t.Fatalf("fragment differs from the whole read: %v", err)
				}
			})
		}
	}
	const markedCall = "\ufeffCall[^n]."
	for _, first := range []bool{true, false} {
		standIns := standInDefinitions([]string{"n"})
		nodes, measure := readRenderingBlock(markedCall, first, standIns)
		if measure.read != nil || len(nodes) != 1 || len(collect(nodes[0], func(n *Node) bool { return n.Type == "footnote_reference" })) != 1 {
			t.Fatalf("first=%v: stand-in read = %+v, %v", first, nodes, measure.read)
		}
		if got := strings.HasPrefix(TextContent(nodes[0]), text.ByteOrderMark); got == first {
			t.Fatalf("first=%v: block text %q keeps the wrong leading mark", first, TextContent(nodes[0]))
		}
	}
}

// Sparse records, fingerprints and stored verdicts read later marks as content instead of
// silently excusing their loss as a stale difference.
func TestBlockRecordsKeepLeadingContentMarks(t *testing.T) {
	t.Parallel()
	before := document(paragraphOf(textOf("\ufeffFirst _literal_ ~ text")), paragraphOf(textOf("\ufeffLater _literal_ ~ text")), paragraphOf(textOf("Tail.")))
	EnsureBlockIDs(before)
	after := shallowCopy(before)
	after.Children = slices.Clone(before.Children)
	after.Children[2] = paragraphOf(textOf("Changed tail."))
	after.Children[2].Attrs.BlockID = before.Children[2].Attrs.BlockID
	previous, offsets, from, err := RenderWithLayout(before)
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, now, err := RenderWithLayout(after)
	if err != nil {
		t.Fatal(err)
	}
	measureLayout(t, previous, from, before)
	measureLayout(t, markdown, now, after)
	if !from.measuredBlocks || !now.measuredBlocks || from.wholeParseRefuses() || now.wholeParseRefuses() {
		t.Fatal("ordinary content marks require a whole parse")
	}
	_, _, _, size := now.Measure(markdown)
	if want := MeasureDocument(markdown); size != want {
		t.Fatalf("block measure = %+v, whole = %+v", size, want)
	}
	back, err := ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	for index := range after.Children {
		nodes, err := now.ParseBlocks(markdown, []int{index})
		if err != nil || len(nodes) != 1 || !nodes[0].Equal(back.Children[index]) || !fingerprint(nodes[0], false).equal(fingerprint(after.Children[index], true), false) {
			t.Fatalf("block %d differs from its whole read: %v", index, err)
		}
	}
	runs := []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockChanged, Blocks: 1}}
	spliced, _, next, ok, cause, _ := from.AgentSplice(previous, offsets, runs, func(index int) (*Node, error) { return after.Children[index], nil })
	if !ok || cause != "" || spliced != markdown || !sameLayout(t, next, now, markdown, after) {
		t.Fatalf("splice differs from whole rendering: ok=%v cause=%q", ok, cause)
	}
	whole, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil {
		t.Fatal(err)
	}
	sparseBefore, sparseAfter := shallowCopy(before), shallowCopy(after)
	sparseBefore.Children, sparseAfter.Children = slices.Clone(before.Children), slices.Clone(after.Children)
	for index := range 2 {
		stand := StandIn(index, nodeSize(before.Children[index]))
		sparseBefore.Children[index], sparseAfter.Children[index] = stand, stand
	}
	verdict, cause := next.StoredVerdictFromBlocks(from, sparseBefore, sparseAfter)
	if cause != "" || verdict.Refusal != nil || whole.Refusal != nil || verdict.Block != whole.Block || !slices.Equal(verdict.Excused, whole.Excused) {
		t.Fatalf("sparse verdict %+v (%q), whole %+v", verdict, cause, whole)
	}
	piece, err := now.ParseSparseFragment("\ufeff# Literal", true, "", NewWriteBudget(), sparseAfter)
	if err != nil || len(piece.Children) != 1 || piece.Children[0].Type != "paragraph" || TextContent(piece) != "\ufeff# Literal" {
		t.Fatalf("sparse fragment loses its content mark: %v", err)
	}
}

// The state carried between blocks uses the whole text's leading-mark rule only at byte zero,
// including front matter and the two distinct readers' open-fence states.
func TestBlockScansRespectTheLeadingMarkPosition(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#shown}\nQuestion?\n:::"
	for _, chunks := range [][]string{
		{"\ufeffCORE-1", "\ufeffCORE-1", "dispatch://CORE-2"},
		{"\ufeff```", "dispatch://CORE-1", "```\n\n" + ask},
		{"Intro.", "\ufeff```", "dispatch://CORE-1\n\n" + ask},
		{"\ufeff---\n~~~\n---", ask + "\n\ndispatch://CORE-1", "~~~"},
		{"\ufeff\ufeff---", ask, "\ufeff:::ask{#hidden}\nQuestion?\n:::"},
	} {
		markdown := strings.Join(chunks, "\n\n") + "\n"
		records := &blockRecords{}
		carry := blockCarry{}
		end := 0
		var ends []uint32
		for index, own := range chunks {
			if index > 0 {
				end += 2
			}
			end += len(own)
			ends = append(ends, uint32(end))
			carry = records.recordCarry(index, carry, own)
		}
		layout := &Layout{ends: ends, records: heldRecords(records)}
		got, err := layout.Mentions(markdown, text.Origins{}, questionResolver(markdown))
		want, wholeErr := mentions.Mentions(markdown, text.Origins{}, questionResolver(markdown))
		if err != nil || wholeErr != nil || !slices.Equal(got, want) {
			t.Fatalf("%q: block mentions %+v (%v), whole %+v (%v)", markdown, got, err, want, wholeErr)
		}
		if got, ok := layout.QuestionBlocks(); !ok || !slices.Equal(got, QuestionBlocks(markdown)) {
			want := QuestionBlocks(markdown)
			t.Fatalf("%q: block questions %+v, whole %+v", markdown, got, want)
		}
	}
}
