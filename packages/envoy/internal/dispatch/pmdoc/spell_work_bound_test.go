package pmdoc

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
)

// craftedParagraph is the paragraph of 300 nodes whose spellings conflict, drawn from seed 11 as
// manyCandidateTrees draws its rows (craftedInline), as pmdoctest.CraftedParagraph draws it too:
// unstopped, its spelling works several times past its bound, and more with its room one byte
// under its first choice.
func craftedParagraph() *Node {
	source := seededSource{state: 11}
	return seededParagraph(craftedInline(&source, 300)...)
}

// craftedDocument is the crafted paragraph and a paragraph after it, its block ids stamped.
func craftedDocument() *Node {
	doc := roundTripDoc(craftedParagraph(), seededParagraph(seededText("after")))
	EnsureBlockIDs(doc)
	return doc
}

// workBoundSlack is how far past its bound a spelling's work can stand where the bound stopped it:
// the work of the one step that crossed it, since the last check found it within the bound, which
// is one write of the block being spelled, its renderer's read-backs of the runs it writes among
// them, and that block's reading in both parses. The crafted rows' block is nearly their whole
// first choice, and that step stays within eight times it.
func workBoundSlack(firstChoice int) uint64 {
	return 8 * uint64(firstChoice)
}

// requireStoppedAtTheBound holds a spelling the work bound stopped: its bound is the first choice's
// (WorkBound), it stopped at the first check that found its work past the bound, by no more than
// the step that crossed it (workBoundSlack), each node that stands lossy in a block that is the
// stop's (blockSpeller.stoppedShort) is named with CauseWorkBound, or with CauseBound where the
// room's fit took it, and no other loss is named. A node the stop names holds its nearest
// spelling: it stands at its removal only where its removal is its nearest lossy rung. Which
// losses report a node the stop cut (Loss.Cut) is held by
// TestTheNodesTheStopCutAreReportedWhateverTheFitDoes.
func requireStoppedAtTheBound(t *testing.T, name string, spelling DocumentSpelling, s *documentSpeller, first int) {
	t.Helper()
	if !spelling.Stopped || spelling.Bound != WorkBound(first) || s.budget.under > spelling.Bound || spelling.Work <= spelling.Bound ||
		spelling.Work-s.budget.under > workBoundSlack(first) {
		t.Fatalf("%s: Stopped=%v Work=%d Bound=%d, last checked within it at %d, want stopped at the first check past %d by a step within %d",
			name, spelling.Stopped, spelling.Work, spelling.Bound, s.budget.under, WorkBound(first), workBoundSlack(first))
	}
	want := map[Loss]int{}
	cut := false
	for _, b := range s.blocks {
		if b == nil {
			continue
		}
		cut = cut || b.cut
		for _, loss := range b.deleted {
			want[loss]++
		}
		for _, n := range b.nodes {
			if b.stoppedShort() && !n.bound && !n.faithful() && n.at == n.removal() && n.removal() != n.nearestLossy() {
				t.Fatalf("%s: a %s node the stop names stands at its removal, rung %d, where its nearest lossy rung is %d", name, n.kind.writer(), n.at, n.nearestLossy())
			}
			cause := CauseNearestSpelling
			switch {
			case n.bound:
				cause = CauseBound
			case b.stoppedShort():
				cause = CauseWorkBound
			}
			for _, shape := range n.shapes() {
				want[Loss{BlockID: n.blockID, Writer: n.kind.writer(), Shape: shape, Cause: cause}]++
			}
		}
	}
	if !cut {
		t.Fatalf("%s: stopped, and no block was cut", name)
	}
	for _, loss := range spelling.Losses {
		loss.Cut = false
		if want[loss] == 0 {
			t.Fatalf("%s: loss %+v names no node standing so", name, loss)
		}
		want[loss]--
	}
	for loss, left := range want {
		if left != 0 {
			t.Fatalf("%s: %d node(s) stand %+v and are not named", name, left, loss)
		}
	}
}

// The work bound stops the crafted paragraph's spelling, with no room and with its room one byte
// under its first choice: its work reaches its bound, each node it leaves lossy is named with
// cause=work-bound (or bound, where the room's fit took it), every node it names holds that
// spelling and every other node reads back as written, and so does the paragraph after it.
func TestTheWorkBoundStopsTheCraftedParagraph(t *testing.T) {
	t.Parallel()
	doc := craftedDocument()
	first := firstChoiceSize(t, doc)
	for _, room := range []int{0, first - 1} {
		t.Run(fmt.Sprintf("room=%d", room), func(t *testing.T) {
			t.Parallel()
			spelling, s, _ := spelledWith(t, doc, room)
			requireStoppedAtTheBound(t, "crafted paragraph", spelling, s, first)
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			requireReadsBack(t, spelling.Markdown, roundTripDoc(s.blocks[0].tree, doc.Children[1]))
		})
	}
}

// A spelling the work bound stopped stores the tree its bytes parse to: its tree is the write parse
// of its markdown, block for block, ids aside, with and without the room one byte under its first
// choice, the crafted paragraph the stop cut among them.
func TestAStoppedSpellingsTreeIsTheParseOfItsBytes(t *testing.T) {
	t.Parallel()
	doc := craftedDocument()
	first := firstChoiceSize(t, doc)
	for _, room := range []int{0, first - 1} {
		spelling, _, _ := spelledWith(t, doc, room)
		if !spelling.Stopped {
			t.Fatalf("room=%d: the crafted paragraph's spelling did not stop", room)
		}
		requireTreeIsTheWriteParse(t, fmt.Sprintf("room=%d", room), spelling)
	}
}

// requireTreeIsTheWriteParse fails unless spelling's tree is the write parse of its markdown, block
// for block, ids aside.
func requireTreeIsTheWriteParse(t *testing.T, name string, spelling DocumentSpelling) {
	t.Helper()
	parsed, err := parseForWrite(spelling.Markdown, nil, NewWriteBudget())
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(spelling.Tree.Children) != len(parsed.Children) {
		t.Fatalf("%s: the tree holds %d blocks, its bytes parse to %d", name, len(spelling.Tree.Children), len(parsed.Children))
	}
	for index, block := range parsed.Children {
		if !spelling.Tree.Children[index].Equal(block) {
			t.Fatalf("%s: block %d of the tree is not the parse of its bytes", name, index)
		}
	}
}

// A spelling's bound is that of its first choice, which its first pass measures with no render of
// its own wherever each block's first write is the block as the first choice writes it: on every
// generated tree, the crafted rows and the crafted paragraph, with and without the room one byte
// under the first choice, its Bound is WorkBound of the first choice's bytes, and a spelling whose
// first pass measured the first choice renders it only where its work passed the bound's least
// value before that pass ended.
func TestASpellingsBoundIsItsFirstChoicesWithNoRenderOfItsOwn(t *testing.T) {
	t.Parallel()
	rows := append(seededTrees(t), manyCandidateTrees()...)
	rows = append(rows, seededTree{name: "crafted paragraph", tree: craftedDocument()})
	measured, spellings := 0, 0
	for _, row := range rows {
		EnsureBlockIDs(row.tree)
		if !HoldsCandidate(row.tree) {
			continue
		}
		first := firstChoiceSize(t, row.tree)
		for _, room := range []int{0, max(1, first-1)} {
			budget := newSpellBudget(nil)
			spelling, _, _, err := spellWithBudget(row.tree, room, budget)
			if err != nil {
				t.Fatal(err)
			}
			if spelling.Bound != WorkBound(first) {
				t.Fatalf("%s/room=%d: Bound=%d, want %d of a first choice of %d bytes", row.name, room, spelling.Bound, WorkBound(first), first)
			}
			spellings++
			if budget.measured {
				measured++
				if !budget.inexact && spelling.Work <= WorkBound(0) {
					t.Fatalf("%s/room=%d: rendered its first choice with its first pass exact and Work=%d", row.name, room, spelling.Work)
				}
			}
		}
	}
	t.Logf("%d of %d spellings rendered their first choice", measured, spellings)
}

// A crafted row the work bound stops runs past its bound to its end with no bound: the bound, not
// the row, is what stops it.
func TestASpellingWithNoWorkBoundRunsPastIt(t *testing.T) {
	t.Parallel()
	var tree *Node
	for _, row := range manyCandidateTrees() {
		if row.name == "paragraph/4" {
			tree = row.tree
		}
	}
	EnsureBlockIDs(tree)
	first := firstChoiceSize(t, tree)
	room := first - 1
	bounded, s, _ := spelledWith(t, tree, room)
	requireStoppedAtTheBound(t, "bounded", bounded, s, first)
	valid, err := ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	unbounded, _, _, err := spellWithBudget(valid.Node(), room, &spellBudget{bound: math.MaxUint64})
	if err != nil {
		t.Fatal(err)
	}
	if unbounded.Stopped || unbounded.Work <= WorkBound(first) {
		t.Fatalf("with no bound: Stopped=%v Work=%d, want it run past %d", unbounded.Stopped, unbounded.Work, WorkBound(first))
	}
}

// fencedThenPlain is a paragraph whose code span holds a line ~~~, which misreads at its first
// choice and reads back at a later rung, and a paragraph of plain holding no candidate after it.
func fencedThenPlain(plain string) *Node {
	doc := roundTripDoc(seededParagraph(seededText("x "), seededCodeSpan("a\n~~~"), seededText(" y")), roundTripParagraph(roundTripText(plain)))
	EnsureBlockIDs(doc)
	return doc
}

// spelledWithin is Spell of tree within bound, a work bound of its own, and the budget it spelled in.
func spelledWithin(t *testing.T, tree *Node, bound uint64) (DocumentSpelling, *spellBudget) {
	t.Helper()
	budget := &spellBudget{bound: bound}
	spelling, _, _, err := spellWithBudget(tree, 0, budget)
	if err != nil {
		t.Fatal(err)
	}
	return spelling, budget
}

// The work bound is checked before a reading is accepted, and on the final whole reading: a link
// title whose lines would open an HTML block and a list item, which misreads as written and reads
// back as written at its next rung, stops at a bound that next reading passes, and takes its
// nearest spelling with cause=work-bound; at a bound only the final whole reading passes, the
// spelling stops at that reading, which cuts no node, so it stores what it stores with no bound.
// Each ends stopped with its Work past its Bound by no more than the step that crossed it, and
// stores the tree its bytes parse to.
func TestTheWorkBoundIsCheckedBeforeAReadingIsAccepted(t *testing.T) {
	t.Parallel()
	doc := roundTripDoc(seededParagraph(seededText(" w "), seededLink("x", "a\n<span>\n+ b"), seededText(" end")), seededParagraph(seededText("after")))
	EnsureBlockIDs(doc)
	first := firstChoiceSize(t, doc)
	unbounded, searched := spelledWithin(t, doc, math.MaxUint64)
	if unbounded.Stopped || searched.searches != 2 || len(unbounded.Losses) != 0 {
		t.Fatalf("with no bound: Stopped=%v after %d searches, losing %v, want the title read back as written after one search of its block and the whole reading",
			unbounded.Stopped, searched.searches, unbounded.Losses)
	}
	for _, row := range []struct {
		name  string
		bound uint64
		cut   bool
	}{
		{"a block's reading", 1, true},
		{"the final whole reading", unbounded.Work - 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			spelling, budget := spelledWithin(t, doc, row.bound)
			if !spelling.Stopped || spelling.Bound != row.bound || budget.under > row.bound || spelling.Work <= row.bound || spelling.Work-budget.under > workBoundSlack(first) {
				t.Fatalf("Stopped=%v Work=%d Bound=%d, last checked within it at %d, want stopped at the first check past %d by a step within %d",
					spelling.Stopped, spelling.Work, spelling.Bound, budget.under, row.bound, workBoundSlack(first))
			}
			requireTreeIsTheWriteParse(t, row.name, spelling)
			if !row.cut {
				if spelling.Markdown != unbounded.Markdown || fmt.Sprint(spelling.Losses) != fmt.Sprint(unbounded.Losses) {
					t.Fatalf("stored %q losing %v, want what the spelling with no bound stores, %q losing %v",
						spelling.Markdown, spelling.Losses, unbounded.Markdown, unbounded.Losses)
				}
				return
			}
			if len(spelling.Losses) == 0 {
				t.Fatalf("no loss, want the title's with cause %s", CauseWorkBound)
			}
			for _, loss := range spelling.Losses {
				if loss.Writer != WriterTitle || loss.Cause != CauseWorkBound {
					t.Fatalf("loss %+v, want only the title's with cause %s", loss, CauseWorkBound)
				}
			}
		})
	}
}

// A block holding no candidate is first read in the spelling's whole reading, which counts no
// block's first reading: a spelling's Work is the same whatever the length of such a block, where
// counting its first reading would add twice its bytes, once for each parse of the whole reading.
func TestAPlainBlocksFirstReadingCostsNoWork(t *testing.T) {
	t.Parallel()
	short, _ := spelledWithin(t, fencedThenPlain("after"), math.MaxUint64)
	long, _ := spelledWithin(t, fencedThenPlain(strings.Repeat("after ", 500)+"end"), math.MaxUint64)
	if short.Stopped || long.Stopped || short.Work != long.Work {
		t.Fatalf("Work=%d with a short plain paragraph and %d with a long one (stopped %v, %v), want the same", short.Work, long.Work, short.Stopped, long.Stopped)
	}
}

// A node a reading read back at its nearest spelling, which the step after that reading takes on to
// its fallback because every node the reading names stands at its last rung (stepNodes), takes its
// nearest spelling again where the next reading passes the work bound. The stop puts each node the
// last reading it took read back at the rung that reading read it at, so a faithful title moved on
// with it returns to its faithful rung, and takes each node that reading named, not read back, to
// its nearest spelling, down from its last rung. No reading of the crafted trees reaches this, so
// the row writes its two readings' verdicts itself: the first misreads the second paragraph alone,
// whose title stands at its last rung, and the second reads back past the bound.
func TestAStopLowersANodeTheFallbackSteppedPastItsNearestSpelling(t *testing.T) {
	t.Parallel()
	block := seededQuote(
		seededParagraph(seededText("x "), seededCodeSpan("a\n~~~"), seededText(" "), seededLink("c", "a\nb"), seededText(" y")),
		seededParagraph(seededText("see "), seededLink("x", "a\n# b")),
	)
	doc := roundTripDoc(block)
	EnsureBlockIDs(doc)
	budget := &spellBudget{bound: math.MaxUint64}
	b := newBlockSpellerIn(doc.Children[0], true, budget)
	if len(b.nodes) != 3 || b.nodes[0].kind != ladderCode || b.nodes[1].kind != ladderLinkTitle || b.nodes[2].kind != ladderLinkTitle {
		t.Fatalf("the quote holds %d ladder nodes, want its code span, its title and the second paragraph's title", len(b.nodes))
	}
	code, title, last := b.nodes[0], b.nodes[1], b.nodes[2]
	references := slices.Index(title.ladder, rungReferences)
	code.at, title.at, last.at = code.nearestLossy(), references, len(last.ladder)-1
	b.build()
	if !b.step(blockVerdict{misread: []misreadAt{{path: last.path}}, parsed: []*Node{b.want}}) {
		t.Fatal("the step after a reading naming the title at its last rung moved no node")
	}
	if code.at != code.nearestLossy()+1 || title.at != references+1 || last.at != len(last.ladder)-1 {
		t.Fatalf("after the step the code span stands at %d (nearest %d), the title at %d (references %d) and the last title at %d of %d, want the first two stepped on and the last kept",
			code.at, code.nearestLossy(), title.at, references, last.at, len(last.ladder))
	}
	budget.bound, budget.work = 1, 2
	moved := b.step(blockVerdict{readsBack: true, parsed: []*Node{b.want}})
	if !moved || !b.cut || code.at != code.nearestLossy() || title.at != references || last.at != last.nearestLossy() {
		t.Fatalf("the stop moved %v (cut %v): the code span stands at %d, want its nearest %d; the title at %d, want references %d; the last title at %d, want its nearest %d",
			moved, b.cut, code.at, code.nearestLossy(), title.at, references, last.at, last.nearestLossy())
	}
}

// The losses report each node the work bound cut (Loss.Cut), whatever cause the byte fit then gives
// it: within a room one byte under its first choice, the crafted paragraph's fit takes on to their
// fallbacks nodes its stop left in their nearest spelling, each named with CauseBound and still
// reported cut, as at least one is; every loss named with CauseWorkBound is reported cut, and none
// named with the nearest spelling.
func TestTheNodesTheStopCutAreReportedWhateverTheFitDoes(t *testing.T) {
	t.Parallel()
	doc := craftedDocument()
	spelling, _, _ := spelledWith(t, doc, firstChoiceSize(t, doc)-1)
	fitted := 0
	for _, loss := range spelling.Losses {
		switch {
		case loss.Cause == CauseWorkBound && !loss.Cut:
			t.Fatalf("loss %+v names the work bound and is not reported cut", loss)
		case loss.Cause == CauseNearestSpelling && loss.Cut:
			t.Fatalf("loss %+v is reported cut and names its nearest spelling", loss)
		case loss.Cause == CauseBound && loss.Cut:
			fitted++
		}
	}
	if !spelling.Stopped || !spelling.Fitted || fitted == 0 {
		t.Fatalf("Stopped=%v Fitted=%v with %d losses of the fit reported cut, want the fit to take a node the stop cut", spelling.Stopped, spelling.Fitted, fitted)
	}
}

// Each spelling has a budget of its own: a second spelling of the crafted paragraph, in a write's
// Spellings or alone, stops where the first did and stores the same, where a budget the first had
// spent would stop the second at its first search.
func TestEachSpellingHasAWorkBudgetOfItsOwn(t *testing.T) {
	t.Parallel()
	doc := craftedDocument()
	first, err := Form{}.Spell(doc)
	if err != nil {
		t.Fatal(err)
	}
	var spellings Spellings
	again, err := spellings.Spell(Form{}, doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, spelling := range []DocumentSpelling{first, again} {
		if !spelling.Stopped || spelling.Markdown != first.Markdown || spelling.Work != first.Work || fmt.Sprint(spelling.Losses) != fmt.Sprint(first.Losses) {
			t.Fatalf("a second spelling: Stopped=%v Work=%d (first %d), same markdown %v, same losses %v",
				spelling.Stopped, spelling.Work, first.Work, spelling.Markdown == first.Markdown, fmt.Sprint(spelling.Losses) == fmt.Sprint(first.Losses))
		}
	}
}

// renderedAndParsed is the bytes the process's render and parse counters count while do runs.
func renderedAndParsed(do func()) uint64 {
	before := spellRenderWork.Load() + spellParseWork.Load()
	do()
	return spellRenderWork.Load() + spellParseWork.Load() - before
}

// A spelling counts in its budget every byte the process's render and parse counters count while
// it runs, its probes, its line judgements, its renders' read-backs, its empty-code decisions and
// the base renders of its fit among them, but the first-choice render its bound is measured on
// where it makes one (spellBudget.measured), which is outside the unit: so its Work, where the
// bound did not stop it, is those counters' bytes less that render and less its blocks' first
// writes and first readings. It is held on the crafted paragraph, the crafted rows and every
// generated tree, with no room and with the room one byte under the first choice, in a run of its
// own, since the counters are the process's.
//
//nolint:paralleltest // its run alone reads the process's render and parse counters (spellRenderWork, spellParseWork), which a test beside it would add to.
func TestASpellingCountsEveryByteItRendersAndParses(t *testing.T) {
	const child = "PMDOC_SPELLING_COUNTS_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 1)
		return
	}
	rows := append([]seededTree{{name: "crafted paragraph", tree: craftedDocument()}}, manyCandidateTrees()...)
	rows = append(rows, seededTrees(t)...)
	spellings := 0
	for _, row := range rows {
		EnsureBlockIDs(row.tree)
		if !HoldsCandidate(row.tree) {
			continue
		}
		first := firstChoiceSize(t, row.tree)
		for _, room := range []int{0, max(1, first-1)} {
			base := renderedAndParsed(func() {
				if _, err := firstChoice(row.tree); err != nil {
					t.Fatal(err)
				}
			})
			budget := newSpellBudget(nil)
			var spelling DocumentSpelling
			total := renderedAndParsed(func() {
				var err error
				if spelling, _, _, err = spellWithBudget(row.tree, room, budget); err != nil {
					t.Fatal(err)
				}
			})
			if !budget.measured {
				base = 0
			}
			if budget.work != total-base {
				t.Fatalf("%s/room=%d: the spelling counted %d bytes, and the process's counters %d less the first choice's %d: %d uncounted",
					row.name, room, budget.work, total, base, int64(total-base)-int64(budget.work))
			}
			if !spelling.Stopped && spelling.Work != total-base-budget.excluded {
				t.Fatalf("%s/room=%d: Work=%d, want %d less the first writes and readings %d", row.name, room, spelling.Work, total-base, budget.excluded)
			}
			spellings++
		}
	}
	alonetest.Measured(t, "%d spellings counted every byte their renders and parses count", spellings)
}
