package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unsafe"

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
				nodes, measure := active.Load().readRenderingBlock(markdown, first, "")
				if measure.read != nil || !blocksAlone(nodes).Equal(blocksAlone(want)) {
					t.Fatalf("block read = %+v, %v; want the whole text's blocks %+v", nodes, measure.read, want)
				}
				atPlace, _, labels, err := active.Load().readBlockAtItsPlace(markdown, first, "")
				if err != nil || !blocksAlone(atPlace).Equal(blocksAlone(want)) {
					t.Fatalf("narrowed read differs from the whole read: %v", err)
				}
				if got := active.Load().sourceLabelsAt(markdown, first); !slices.Equal(got, labels) {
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
		nodes, measure := active.Load().readRenderingBlock(markedCall, first, standIns)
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
	fromCause := headWholePath(editCostRendering{markdown: previous, offsets: offsets, layout: from}, before)
	nowCause := headWholePath(editCostRendering{markdown: markdown, layout: now}, after)
	if !from.measuredBlocks || !now.measuredBlocks || fromCause != "" || nowCause != "" {
		t.Fatalf("ordinary content marks require a whole parse: the server takes the whole path before the edit with %q and after it with %q", fromCause, nowCause)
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
		nodes, stands, err := readTouchedBlock(markdown, now, index)
		if err != nil || !stands || len(nodes) != 1 || !nodes[0].Equal(back.Children[index]) || !active.Load().fingerprint(nodes[0], false).equal(active.Load().fingerprint(after.Children[index], true), false) {
			t.Fatalf("block %d differs from its whole read (its records say it reads at its place: %v): %v", index, stands, err)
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
		stand := newStandIn(index, nodeSize(before.Children[index]))
		sparseBefore.Children[index], sparseAfter.Children[index] = stand, stand
	}
	verdict, cause := next.StoredVerdictFromBlocks(from, sparseTree(sparseBefore), sparseTree(sparseAfter))
	if cause != "" || verdict.Refusal != nil || whole.Refusal != nil || verdict.Block != whole.Block || !slices.Equal(verdict.Excused, whole.Excused) {
		t.Fatalf("sparse verdict %+v (%q), whole %+v", verdict, cause, whole)
	}
	piece, err := now.ParseSparseFragment("\ufeff# Literal", true, "", NewWriteBudget(), sparseTree(sparseAfter))
	if err != nil || len(piece.Children) != 1 || piece.Children[0].Type != "paragraph" || TextContent(piece) != "\ufeff# Literal" {
		t.Fatalf("sparse fragment loses its content mark: %v", err)
	}
}

// A carry may delete every block before a paragraph starting with a content mark. Both of that
// paragraph's inline spellings must already exist before the first answer-set key is tried.
func TestCarryStreamSpellsContentMarksAtItsNewStart(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#q1 urgency=\"low\"}\nWhich?\n\n- Yes\n- No\n:::\n"
	for _, words := range []string{"\ufeffWords.", "\ufeff_literal_", "\ufeff*a* ~~b~~ ~", "\ufeff\ufeff# Heading", "\ufeffLiteral [^n]."} {
		for _, markFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/first=%v", words, markFirst), func(t *testing.T) {
				tree := parsedTree(t, ask)
				// Dropping the ask drops a definition, so an untouched paragraph's footnote
				// escapes may change at the same time as its leading-mark spelling.
				definition := parsedTree(t, "[^n]: A note.\n").Children[0]
				option := tree.Children[0].Children[1].Children[0]
				option.Children = append(option.Children, definition)
				marked := paragraphOf(textOf(words))
				if markFirst {
					tree.Children = append([]*Node{marked}, tree.Children...)
				} else {
					tree.Children = append(tree.Children, marked)
				}
				tree.Children = append(tree.Children, paragraphOf(textOf("Tail.")))
				EnsureBlockIDs(tree)
				markdown, offsets, layout, err := RenderWithLayout(tree)
				if err != nil {
					t.Fatal(err)
				}
				measureLayout(t, markdown, layout, tree)
				for key := range 4 {
					opts := CarryOptions{Mask: CarryMask(key), ApproverAnswered: map[string]bool{"q1": true}}
					neutral, took := NeutralCarry(tree, opts)
					want, err := Render(neutral)
					if err != nil {
						t.Fatal(err)
					}
					var stream CarryStream
					var streamErr error
					whole, blocks, parses := RenderActivityForTest(func() { stream, streamErr = layout.CarryStream(markdown, offsets, opts) })
					if streamErr != nil || whole != 0 || blocks != 0 || parses != 0 || stream.String() != want || stream.Took != took {
						t.Fatalf("key=%d: stream %q (%v), whole %q; activity %d/%d/%d", key, stream.String(), streamErr, want, whole, blocks, parses)
					}
				}
			})
		}
	}
}

// TestCarryInputsAccountForLeadingMarkVariants holds the carry inputs a measured layout counts
// (AddedBytesForTest) to the leading-mark variants its units keep: a document whose paragraphs
// open with a content mark counts at least those variants' text and escapes more than the same
// document without the marks, whose units keep none.
func TestCarryInputsAccountForLeadingMarkVariants(t *testing.T) {
	t.Parallel()
	const references = 257
	words := strings.Repeat("Literal [^n] text. ", references)
	measured := func(mark string) *Layout {
		tree := document(paragraphOf(textOf(mark+words)), paragraphOf(textOf(mark+words)),
			parsedTree(t, "[^n]: A note.\n").Children[0])
		markdown, _, layout, err := RenderWithLayout(tree)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, markdown, layout, tree)
		return layout
	}
	marked, plain := measured("\ufeff"), measured("")
	units, ok := marked.carryUnits()
	if !ok {
		t.Fatal("a measured layout answers no carry units")
	}
	variants, least := 0, 0
	for _, block := range units {
		if variant := block.unit.extra().leading; variant != nil {
			variants++
			if len(variant.text) < len(words) || len(variant.escapes) != references {
				t.Fatalf("leading variant has %d text bytes and %d escapes, want at least %d bytes and %d escapes",
					len(variant.text), len(variant.escapes), len(words), references)
			}
			least += len(variant.text) + len(variant.escapes)*int(unsafe.Sizeof(carryEscape{}))
		}
	}
	if variants != 2 {
		t.Fatalf("recorded %d leading variants, want both BOM paragraphs", variants)
	}
	_, markedParts := marked.AddedBytesForTest()
	_, plainParts := plain.AddedBytesForTest()
	if more := markedParts["carry inputs"] - plainParts["carry inputs"]; more < least {
		t.Fatalf("the marked document's carry inputs count %d bytes more than the same document's without the marks, want at least the %d bytes of its leading variants' text and escapes", more, least)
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
			carry = records.recordCarry(active.Load(), index, carry, own)
		}
		layout := &Layout{manifest: active.Load(), ends: ends, records: heldRecords(records)}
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
