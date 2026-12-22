package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
)

func TestRestoringCodeSplitsTheHeadersOfLaterCode(t *testing.T) {
	t.Parallel()
	for _, count := range []int{3, 192} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			children := []*Node{seededText("a "), seededCodeSpan("p|``q")}
			for range count {
				children = append(children, seededText(" "), seededCodeSpan("x\n|-|\ny"))
			}
			children = append(children, seededText(" end"))
			b := newBlockSpeller(seededParagraph(children...), true)
			for _, n := range b.nodes {
				if n.kind == ladderCode && n.codeKey(false) == "x\n|-|\ny" {
					n.at = slices.Index(n.ladder, rungRemoval)
					if n.at < 0 {
						t.Fatal("the code has no removal spelling")
					}
				}
			}
			r, at := renderedRestoreBlock(t, b)
			if err := b.restore(r, at); err != nil {
				t.Fatal(err)
			}
			requireReadsBack(t, r.b.String(), &Node{Type: "doc", Children: []*Node{b.tree}})
			original, codes := 0, 0
			Walk(b.tree, func(node *Node) bool {
				if isCodeText(node) {
					codes++
					if node.Text == "x\n|-|\ny" {
						original++
					}
				}
				return true
			})
			if original == 0 || codes != count+1 {
				t.Fatalf("kept %d original multiline spans and %d code spans, want an original and all %d code spans", original, codes, count+1)
			}
			if count == 3 {
				requireRestoreFixedPoint(t, b)
			}
		})
	}
}

// A restore reads the moves of a block's textblocks together and takes each move that reads back.
// Where its reading misreads only inside textblocks that hold its moves, it keeps the textblocks
// that read back and halves the moves of the misread ones together: the second and the fourth
// paragraphs read back, the first misreads alone, and in the third the first of its two code spans
// misreads and the second reads back. That batch is read fewer times than halving it alone reads
// it. Where a move opens a fence over the paragraphs after it, the reading is not local and the
// batch is halved.
//
//nolint:paralleltest // its run alone reads the process's spelling work counters (spellWorkSnapshot), which a test beside it would add to.
func TestARestoreTakesBackEachTextblockThatReadsBack(t *testing.T) {
	const child = "PMDOC_RESTORE_TOGETHER_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 1)
		return
	}
	paragraph := func(codes ...string) *Node {
		children := []*Node{seededText("x ")}
		for index, code := range codes {
			if index > 0 {
				children = append(children, seededText(" y "))
			}
			children = append(children, seededCodeSpan(code))
		}
		return seededParagraph(append(children, seededText(" z"))...)
	}
	local := [][]string{{"b\n|-|\nc"}, {"&\n``"}, {"b\n|-|\nc", "&\n``"}, {"&\n``"}}
	fence := [][]string{{"a\n```\nb"}, {"&\n``"}, {"b\n|-|\nc"}, {"&\n``"}}
	speller := func(codes [][]string) *blockSpeller {
		var paragraphs []*Node
		for _, spans := range codes {
			paragraphs = append(paragraphs, paragraph(spans...))
		}
		typed := seededCallout(paragraphs...)
		typed.Attrs.BlockID = Some("typed")
		b := newBlockSpeller(typed, true)
		for _, n := range b.nodes {
			n.untried = false
			if n.at = slices.Index(n.ladder, rungRemoval); n.at < 0 {
				t.Fatal("the code has no removal spelling")
			}
		}
		return b
	}
	for name, codes := range map[string][][]string{"local": local, "a fence": fence} {
		b := speller(codes)
		r, at := renderedRestoreBlock(t, b)
		if err := b.restore(r, at); err != nil {
			t.Fatal(err)
		}
		requireReadsBack(t, r.b.String(), &Node{Type: "doc", Children: []*Node{b.tree}})
		for index, n := range b.nodes {
			if back := n.codeKey(false) == "&\n``"; back != (n.at == 0) {
				t.Fatalf("%s: code span %d stands at rung %d of %v", name, index, n.at, n.ladder)
			}
		}
		requireRestoreFixedPoint(t, b)
	}
	// The local batch, every node back to its first choice, read together and by halves alone.
	batch := func(restore func(*blockSpeller, *renderer, blockPlace, []restoreMove) (bool, bool, error)) (uint64, string) {
		b := speller(local)
		r, at := renderedRestoreBlock(t, b)
		moves := make([]restoreMove, len(b.nodes))
		for index, n := range b.nodes {
			moves[index] = restoreMove{node: n, before: n.at, next: 0}
		}
		before := spellWorkSnapshot()
		if _, _, err := restore(b, r, at, moves); err != nil {
			t.Fatal(err)
		}
		return spellWorkSnapshot().minus(before).parsed, b.rungsKey()
	}
	together, rungs := batch((*blockSpeller).restoreTogether)
	halved, halvedRungs := batch((*blockSpeller).halveBatch)
	if rungs != halvedRungs || together >= halved {
		t.Fatalf("reading the batch together parsed %d bytes to rungs %q, halving it %d bytes to rungs %q", together, rungs, halved, halvedRungs)
	}
	alonetest.Measured(t, "the local batch: together parsed %d bytes, by halves %d", together, halved)
}

func TestSteppedTitlesKeepReferencesWithoutChangingTheirContent(t *testing.T) {
	t.Parallel()
	const count = 96
	children := []*Node{seededText(strings.Repeat("a", 1030) + " " + strings.Repeat("y|", 8192) + "y ")}
	for index := range count {
		children = append(children, seededLink(fmt.Sprintf("link%d", index), "c\n|-|-|\nd"), seededText(" "))
	}
	children = append(children, seededText("end"))
	b := newBlockSpeller(seededParagraph(children...), true)
	for _, n := range b.nodes {
		if n.kind == ladderLinkTitle {
			n.at = slices.Index(n.ladder, rungReferences)
		}
	}
	r, at := renderedRestoreBlock(t, b)
	before := r.b.String()
	if err := b.restore(r, at); err != nil {
		t.Fatal(err)
	}
	if r.b.String() != before {
		t.Fatal("an ordinary restore changed a faithful title's reference spelling")
	}
	requireReadsBack(t, before, &Node{Type: "doc", Children: []*Node{seededParagraph(children...)}})
}

func TestRawTitleRestorationReadsHeaderEdgesAndCodeChildren(t *testing.T) {
	t.Parallel()
	for _, outer := range []bool{false, true} {
		for _, slashes := range []string{"", "\\", "\\\\"} {
			for width := 2; width <= 5; width++ {
				for _, offset := range []int{-1, 0, 1, 2} {
					name := fmt.Sprintf("outer=%v/slashes=%d/width=%d/offset=%d", outer, len(slashes), width, offset)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						prefix := strings.Repeat("a", 1030) + " "
						if outer {
							prefix = "|" + prefix
						}
						for range width + offset - 1 {
							prefix += "y" + slashes + "|"
						}
						prefix += "y "
						row := strings.Repeat("|-", width)
						if !outer {
							row = strings.TrimPrefix(row, "|")
						}
						requireRawTitleRestore(t, []*Node{seededText(prefix), seededLink("x", "c\n"+row+"\nd"), seededText(" end")})
					})
				}
			}
		}
	}
	t.Run("an earlier long code span", func(t *testing.T) {
		t.Parallel()
		requireRawTitleRestore(t, []*Node{seededCodeSpan(strings.Repeat("a", 3000) + "``"), seededText(" "), seededLink("x", "c\n|-|-|\nd"), seededText(" end")})
	})
	t.Run("a multiline code child in a titled link", func(t *testing.T) {
		t.Parallel()
		code := seededCodeSpan("x\nz")
		code.Marks = append(code.Marks, seededLink("", "a\n# b").Marks...)
		requireRawTitleRestore(t, []*Node{seededText("a | b "), code, seededText(" end")})
	})
}

func TestCheckedRestoreKeepsAFirstChoiceThatAlreadyReadsBack(t *testing.T) {
	t.Parallel()
	b := newBlockSpeller(seededParagraph(seededText("see "), seededLink("x", "a\nb")), true)
	r, at := renderedRestoreBlock(t, b)
	before := r.b.String()
	if err := b.restore(r, at); err != nil {
		t.Fatal(err)
	}
	if r.b.String() != before {
		t.Fatal("a title that did not step changed its first-choice bytes")
	}
	requireReadsBack(t, before, &Node{Type: "doc", Children: []*Node{b.tree}})
}

func requireRawTitleRestore(t *testing.T, children []*Node) {
	t.Helper()
	b := newBlockSpeller(seededParagraph(children...), true)
	for _, n := range b.nodes {
		if n.kind == ladderLinkTitle {
			n.at = slices.Index(n.ladder, rungReferences)
			if n.at < 0 {
				t.Fatal("the title has no reference spelling")
			}
		}
	}
	r, at := renderedRestoreBlock(t, b)
	if err := b.restoreRawTitles(r, at); err != nil {
		t.Fatal(err)
	}
	requireReadsBack(t, r.b.String(), &Node{Type: "doc", Children: []*Node{b.tree}})
	if !asWritten(b.tree).Equal(asWritten(b.written)) {
		t.Fatal("trying raw titles changed the title attributes or label content")
	}
}

func TestRawTitleRestoreLeavesBoundTitlesAtTheirReferences(t *testing.T) {
	t.Parallel()
	b := newBlockSpeller(seededParagraph(seededText("see "), seededLink("x", "a\nb")), true)
	for _, n := range b.nodes {
		if n.kind == ladderLinkTitle {
			n.at = slices.Index(n.ladder, rungReferences)
			n.bound = true
		}
	}
	r, at := renderedRestoreBlock(t, b)
	before := r.b.String()
	if err := b.restoreRawTitles(r, at); err != nil {
		t.Fatal(err)
	}
	if r.b.String() != before {
		t.Fatal("raw title restoration changed a spelling owned by the byte bound")
	}
	requireReadsBack(t, before, &Node{Type: "doc", Children: []*Node{b.tree}})
}

// A block the bound shortens to the release before's bytes for it keeps the fewest of its steps,
// from its end, that bring it within them, though the steps' predicted savings leave out what the
// renderer writes around a node: here the HTML value's removal saves its escaped text and the space
// it trims, one byte more than predicted, so the title before it keeps its fallback.
func TestShortenKeepsTheFewestStepsThatBringABlockWithinItsBytes(t *testing.T) {
	t.Parallel()
	tree := roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "p\n\nq"), roundTripText(" and "),
		roundTripHTML("<b title=\"a\n*a* *b* *c*\">"), roundTripText(" end")))
	EnsureBlockIDs(tree)
	s, err := spellDocument(tree, maxSpanCells, false)
	if err != nil {
		t.Fatal(err)
	}
	trial := newBoundRendering(s)
	b := s.blocks[0]
	title, html := b.nodes[0], b.nodes[1]
	for _, n := range b.nodes {
		n.toFallback()
		n.bound = true
	}
	html.at = html.removal()
	b.build()
	if err := trial.refresh(0); err != nil {
		t.Fatal(err)
	}
	span := len(s.parts[0].bytes)
	html.at = slices.Index(html.ladder, rungFallback)
	b.build()
	if err := trial.refresh(0); err != nil {
		t.Fatal(err)
	}
	if over, predicted := len(s.parts[0].bytes)-span, html.savedBy(html.removal()); predicted >= over {
		t.Fatalf("the HTML value's removal is predicted to save %d of the %d bytes over, want fewer", predicted, over)
	}
	if err := s.shorten(trial, []int{0}, map[int]int{0: span}); err != nil {
		t.Fatal(err)
	}
	if title.rung() != rungFallback || html.rung() != rungRemoval {
		t.Fatalf("shorten left the title at %v and the HTML value at %v, want the title at its fallback and the value removed", title.rung(), html.rung())
	}
	if got := len(s.parts[0].bytes); got != span {
		t.Fatalf("shorten wrote %d bytes, want %d", got, span)
	}
}

// Where every node took its fallback and the document still passes its room, nodes step past their
// fallbacks from the document's end, and only as many as the room needs: a removal saves more than
// its fallback's upper bound predicts, so here removing the last title alone fits, and the title
// before it keeps its fallback.
func TestStepsPastTheFallbackStopWhereTheDocumentFits(t *testing.T) {
	t.Parallel()
	filler := strings.TrimSpace(strings.Repeat("filler text ", 30))
	var blocks []*Node
	for range 20 {
		blocks = append(blocks, roundTripParagraph(roundTripText(filler)))
	}
	blocks = append(blocks, roundTripParagraph(roundTripLink("x", "p\n\nq"), roundTripText(" "), roundTripLink("y", "a \"b\" c\n\n\"d\"")))
	tree := roundTripDoc(blocks...)
	EnsureBlockIDs(tree)
	keptFallback := "[x](https://u.test \"p  q\") [y](https://u.test)\n"
	prefix := strings.Repeat(filler+"\n\n", 20)
	room := len(prefix+keptFallback) + 6
	spelling, _, _ := spelledWith(t, tree, room)
	if !spelling.Fits || spelling.Markdown != prefix+keptFallback {
		t.Fatalf("Spell() within %d bytes fits %v and ends %q, want the first title's fallback and the second title removed", room, spelling.Fits, spelling.Markdown[max(0, len(spelling.Markdown)-80):])
	}
	if got := lossKeys(spelling.Losses); !slices.Equal(got, []string{"title/line-break/bound", "title/removed/bound"}) {
		t.Fatalf("Spell() losses = %v", got)
	}
}

func renderedRestoreBlock(t *testing.T, b *blockSpeller) (*renderer, blockPlace) {
	t.Helper()
	b.build()
	r := &renderer{spanBudget: maxSpanCells, mode: renderSpelled}
	at := blockPlace{first: true, last: true, notes: documentFootnotes(b.written), start: r.mark()}
	b.writeAt(r, at.index)
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r, at
}

func requireRestoreFixedPoint(t *testing.T, b *blockSpeller) {
	t.Helper()
	for _, n := range b.nodes {
		stored := n.at
		for next := range stored {
			n.at = next
			r, at := renderedRestoreBlock(t, b)
			verdict, err := b.readAt(r, at, false)
			if err != nil {
				t.Fatal(err)
			}
			if verdict.readsBack {
				t.Fatalf("a code span kept at rung %d reads back at rung %d", stored, next)
			}
		}
		n.at = stored
	}
	b.build()
}
