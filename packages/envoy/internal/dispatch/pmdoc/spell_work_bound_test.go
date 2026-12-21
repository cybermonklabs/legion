package pmdoc

import (
	"fmt"
	"math"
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
// spelling: it stands at its removal only where its removal is its nearest lossy rung.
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
