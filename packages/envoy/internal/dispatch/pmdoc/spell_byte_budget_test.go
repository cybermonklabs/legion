package pmdoc

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/alonetest"
)

func firstChoiceSize(t testing.TB, tree *Node) int {
	t.Helper()
	r, err := writeDocument(tree, maxSpanCells, false, renderSpelled, &spellRungs{})
	if err != nil {
		t.Fatal(err)
	}
	return r.b.Len()
}

// requireSpellByteBudget fails unless work is at most 40 times the larger of the first choice's
// and the final rendering's bytes, plus 256 KiB for the fixed number of whole passes a spelling
// makes.
func requireSpellByteBudget(t testing.TB, name string, first, final int, work spellWork) {
	t.Helper()
	limit := uint64(40*max(first, final) + 256*1024)
	if work.total() > limit {
		t.Errorf("%s: first=%d final=%d rendered=%d parsed=%d scanned=%d copied=%d total=%d, limit=%d",
			name, first, final, work.rendered, work.parsed, work.scanned, work.copied, work.total(), limit)
	}
}

// workPerByte is work per byte of the larger of the first choice and the final rendering.
func workPerByte(first, final int, work spellWork) float64 {
	return float64(work.total()) / float64(max(first, final))
}

// requireWorkGrowsLinearly fails unless a cost row's work per byte at four times the candidates,
// large, is at most a tenth above its work per byte at the smaller count, small.
func requireWorkGrowsLinearly(t testing.TB, name string, small, large float64) {
	t.Helper()
	if large > small*1.1 {
		t.Errorf("%s: %.2f bytes of work per byte at four times the candidates, %.2f at the smaller count", name, large, small)
	}
}

// Each generated tree is spelled within the byte work budget (requireSpellByteBudget), with no
// room and with its room one byte under its first choice. The crafted rows (manyCandidateTrees)
// are held to the work bound instead, in its own unit: a crafted row the
// bound stops reaches it by no more than one block's write and reading (requireStoppedAtTheBound),
// naming each node it leaves lossy with cause=work-bound, and one it does not stop stays within it.
//
//nolint:paralleltest // its run alone reads the process's spelling work counters (spellWorkSnapshot), which a test beside it would add to.
func TestGeneratedSpellingsKeepTheirByteWorkBudget(t *testing.T) {
	const child = "PMDOC_GENERATED_BYTE_WORK_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 1)
		return
	}
	generated, crafted := seededTrees(t), manyCandidateTrees()
	attempts := 0
	var total uint64
	for index, row := range append(generated, crafted...) {
		EnsureBlockIDs(row.tree)
		first := firstChoiceSize(t, row.tree)
		for _, room := range []int{0, max(1, first-1)} {
			name := fmt.Sprintf("%s/room=%d", row.name, room)
			before := spellWorkSnapshot()
			spelling, s, missed := spelledWith(t, row.tree, room)
			work := spellingWork(t, spellWorkSnapshot().minus(before), s, row.tree)
			switch {
			case index < len(generated):
				requireSpellByteBudget(t, name, first, len(spelling.Markdown), work)
			case spelling.Stopped:
				requireStoppedAtTheBound(t, name, spelling, s, first)
			case spelling.Work > spelling.Bound:
				t.Errorf("%s: Work=%d past Bound=%d, and not stopped", name, spelling.Work, spelling.Bound)
			}
			if index >= len(generated) {
				t.Logf("%s: first=%d Work=%d Bound=%d Stopped=%v step=%d total=%d", name, first, spelling.Work, spelling.Bound, spelling.Stopped, spelling.Work-s.budget.under, work.total())
			}
			stored, _ := seededStored(t, row.tree, spelling)
			requireReadsBack(t, stored, spelling.Tree)
			if len(missed) != 0 {
				t.Fatalf("%s: whole reading misread blocks %v", name, missed)
			}
			total += work.total()
			attempts++
		}
	}
	alonetest.Measured(t, "%d generated trees, %d ordinary/near-bound spells, %d byte visits", len(generated)+len(crafted), attempts, total)
}

//nolint:paralleltest // its run alone reads the process's spelling work counters (spellWorkSnapshot), which a test beside it would add to.
func TestSpellAndSpliceKeepTheirByteWorkBudget(t *testing.T) {
	const child = "PMDOC_SPELL_SPLICE_BYTE_WORK_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 12)
		return
	}
	for _, kind := range []string{"titles", "code"} {
		perByte := map[string][]float64{}
		for _, count := range []int{250, 1_000} {
			var candidate, plain []*Node
			for range count {
				candidate = append(candidate, roundTripText(" a "))
				plain = append(plain, roundTripText(" a "))
				if kind == "titles" {
					candidate = append(candidate, roundTripLink("x", "a\n<span>\n+ b"))
					plain = append(plain, roundTripLink("x", "a span b"))
				} else {
					candidate = append(candidate, roundTripCode("&\n``"))
					plain = append(plain, roundTripCode("code"))
				}
			}
			build := func(inline []*Node) *Node {
				blocks := []*Node{roundTripParagraph(inline...)}
				// The filler scales with the candidates, so a row whose work grows linearly reads
				// the same work per byte at both counts.
				filler := strings.TrimSpace(strings.Repeat("filler text ", 30))
				for range (MaxDocumentBytes - 64*1024) / (len(filler) + 2) * count / 1_000 {
					blocks = append(blocks, roundTripParagraph(roundTripText(filler)))
				}
				tree := roundTripDoc(blocks...)
				EnsureBlockIDs(tree)
				return tree
			}
			tree, innocent := build(candidate), build(plain)
			first := firstChoiceSize(t, tree)
			before, started := spellWorkSnapshot(), time.Now()
			spelling, s, missed := spelledWith(t, tree, 0)
			snapshot, took := spellWorkSnapshot().minus(before), time.Since(started)
			work := spellingWork(t, snapshot, s, tree)
			name := fmt.Sprintf("%s Spell", kind)
			requireSpellByteBudget(t, fmt.Sprintf("%s, %d candidates", name, count), first, len(spelling.Markdown), work)
			perByte[name] = append(perByte[name], workPerByte(first, len(spelling.Markdown), work))
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			if len(missed) != 0 {
				t.Fatalf("%s: whole reading misread blocks %v", kind, missed)
			}
			alonetest.Measured(t, "%s, %d candidates: first=%d final=%d rendered=%d parsed=%d scanned=%d copied=%d total=%d, %v",
				name, count, first, len(spelling.Markdown), work.rendered, work.parsed, work.scanned, work.copied, work.total(), took)
			for _, row := range []struct {
				name string
				tree *Node
			}{{"candidate", tree}, {"no candidate", innocent}} {
				markdown, offsets, layout, err := RenderWithLayout(row.tree)
				if err != nil {
					t.Fatal(err)
				}
				after := *row.tree
				after.Children = append([]*Node(nil), row.tree.Children...)
				changed := *row.tree.Children[0]
				changed.Children = append(append([]*Node(nil), changed.Children...), roundTripText(" edited"))
				after.Children[0] = &changed
				first := firstChoiceSize(t, &after)
				runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(after.Children) - 1}}
				before, started := spellWorkSnapshot(), time.Now()
				got, _, _, ok := layout.Splice(markdown, offsets, runs, func(index int) (*Node, error) { return after.Children[index], nil })
				work, took := spellWorkSnapshot().minus(before), time.Since(started)
				if !ok {
					t.Fatalf("%s/%s: the edit did not splice", kind, row.name)
				}
				name := fmt.Sprintf("%s/%s splice", kind, row.name)
				requireSpellByteBudget(t, fmt.Sprintf("%s, %d candidates", name, count), first, len(got), work)
				// A splice reads the block it writes, so its work is per byte of that block.
				block := firstChoiceSize(t, roundTripDoc(&changed))
				perByte[name] = append(perByte[name], float64(work.total())/float64(block))
				want, err := Render(&after)
				if err != nil || got != want {
					t.Fatalf("%s/%s: splice differs from the whole rendering: %v", kind, row.name, err)
				}
				alonetest.Measured(t, "%s, %d candidates: block=%d rendered=%d parsed=%d scanned=%d copied=%d total=%d, %v",
					name, count, block, work.rendered, work.parsed, work.scanned, work.copied, work.total(), took)
			}
		}
		for name, rates := range perByte {
			requireWorkGrowsLinearly(t, name, rates[0], rates[1])
		}
	}
}

// A paragraph whose first code span holds a table's delimiter row of as many cells as the line
// before it, which makes a table wherever its line feed is written, though another line before it
// would keep it, steps every code span after it for that one's misread, though each reads back as
// written. The restore brings them back together in one reading, and its halves leave the first
// one lossy, so the work grows with the paragraph: a restore that read one node at a time would
// read it once a node.
//
//nolint:paralleltest // its run alone reads the process's spelling work counters (spellWorkSnapshot), which a test beside it would add to.
func TestABatchedRestoreKeepsItsByteWorkBudget(t *testing.T) {
	const child = "PMDOC_BATCHED_RESTORE_BYTE_WORK_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 2)
		return
	}
	var perByte []float64
	for _, count := range []int{250, 1_000} {
		inline := []*Node{roundTripText("x "), roundTripCode("b\n|-|\nc")}
		for range count {
			inline = append(inline, roundTripText(" a "), roundTripCode("&\n``"))
		}
		blocks := []*Node{roundTripParagraph(inline...)}
		filler := strings.TrimSpace(strings.Repeat("filler text ", 30))
		for range (MaxDocumentBytes - 64*1024) / (len(filler) + 2) * count / 1_000 {
			blocks = append(blocks, roundTripParagraph(roundTripText(filler)))
		}
		tree := roundTripDoc(blocks...)
		EnsureBlockIDs(tree)
		first := firstChoiceSize(t, tree)
		before, started := spellWorkSnapshot(), time.Now()
		spelling, s, missed := spelledWith(t, tree, 0)
		snapshot, took := spellWorkSnapshot().minus(before), time.Since(started)
		work := spellingWork(t, snapshot, s, tree)
		requireReadsBack(t, spelling.Markdown, spelling.Tree)
		if len(missed) != 0 {
			t.Fatalf("whole reading misread blocks %v", missed)
		}
		if paragraph := s.blocks[0]; paragraph.reading.rounds < 2 || len(spelling.Losses) != 1 {
			t.Fatalf("Spell() stepped the paragraph %d times and lost %v, want a step for the first code span and its loss alone",
				paragraph.reading.rounds-1, spelling.Losses)
		}
		name := fmt.Sprintf("batched restore, %d candidates", count)
		requireSpellByteBudget(t, name, first, len(spelling.Markdown), work)
		perByte = append(perByte, workPerByte(first, len(spelling.Markdown), work))
		alonetest.Measured(t, "%s: first=%d final=%d rounds=%d rendered=%d parsed=%d scanned=%d copied=%d total=%d, %v",
			name, first, len(spelling.Markdown), s.blocks[0].reading.rounds, work.rendered, work.parsed, work.scanned, work.copied, work.total(), took)
		requireNoListedSpellingReadsBack(t, s)
	}
	requireWorkGrowsLinearly(t, "batched restore", perByte[0], perByte[1])
}

// A list whose items each hold a candidate, and a typed block of paragraphs that each hold one, are
// each one top-level block of as many textblocks, which a build writes again whole on every reading,
// so their work grows with the block, not with its square: code spans that read back as written,
// HTML values that read back as two HTML nodes and take their lossy rung untried (oneHTMLConstruct),
// and code spans that misread at their first choice, where the delimiter row after a paragraph's
// line of one cell makes a table, and step, every paragraph together.
//
//nolint:paralleltest // its run alone reads the process's spelling work counters (spellWorkSnapshot), which a test beside it would add to.
func TestAListOfCandidatesKeepsItsByteWorkBudget(t *testing.T) {
	const child = "PMDOC_LIST_BYTE_WORK_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 6)
		return
	}
	repeated := func(count int, block func() *Node) []*Node {
		blocks := make([]*Node, count)
		for index := range blocks {
			blocks[index] = block()
		}
		return blocks
	}
	item := func(node func() *Node) func() *Node {
		return func() *Node { return seededItem(roundTripParagraph(roundTripText("x "), node(), roundTripText(" y"))) }
	}
	for _, row := range []struct {
		name     string
		block    func(count int) *Node
		readings int
	}{
		{"a list of code spans reading back", func(count int) *Node {
			return seededBulletList(repeated(count, item(func() *Node { return roundTripCode("&\n``") }))...)
		}, 1},
		{"a list of HTML values read back as two", func(count int) *Node {
			return seededBulletList(repeated(count, item(func() *Node { return roundTripHTML("<b>\n</b>") }))...)
		}, 1},
		{"a typed block of code spans misreading", func(count int) *Node {
			return seededCallout(repeated(count, func() *Node {
				return roundTripParagraph(roundTripText("x "), roundTripCode("b\n|-|\nc"), roundTripText(" y"))
			})...)
		}, 2},
	} {
		var perByte []float64
		for _, count := range []int{250, 1_000} {
			blocks := []*Node{row.block(count)}
			filler := strings.TrimSpace(strings.Repeat("filler text ", 30))
			for range (MaxDocumentBytes - 128*1024) / (len(filler) + 2) * count / 1_000 {
				blocks = append(blocks, roundTripParagraph(roundTripText(filler)))
			}
			tree := roundTripDoc(blocks...)
			EnsureBlockIDs(tree)
			first := firstChoiceSize(t, tree)
			before, started := spellWorkSnapshot(), time.Now()
			spelling, s, missed := spelledWith(t, tree, 0)
			snapshot, took := spellWorkSnapshot().minus(before), time.Since(started)
			work := spellingWork(t, snapshot, s, tree)
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			if len(missed) != 0 {
				t.Fatalf("%s: whole reading misread blocks %v", row.name, missed)
			}
			if rounds := s.blocks[0].reading.rounds; rounds < row.readings {
				t.Fatalf("%s: the block was read %d times, want at least %d", row.name, rounds, row.readings)
			}
			name := fmt.Sprintf("%s, %d items", row.name, count)
			requireSpellByteBudget(t, name, first, len(spelling.Markdown), work)
			perByte = append(perByte, workPerByte(first, len(spelling.Markdown), work))
			alonetest.Measured(t, "%s: first=%d final=%d losses=%d rendered=%d parsed=%d scanned=%d copied=%d total=%d, %v",
				name, first, len(spelling.Markdown), len(spelling.Losses), work.rendered, work.parsed, work.scanned, work.copied, work.total(), took)
		}
		requireWorkGrowsLinearly(t, row.name, perByte[0], perByte[1])
	}
}

// A paragraph of nodes that no faithful rung writes in any place (holdsUnkeptLine) is spelled with
// no restore trial of theirs, so its work grows with the paragraph, not with its square.
//
//nolint:paralleltest // its run alone reads the process's spelling work counters (spellWorkSnapshot), which a test beside it would add to.
func TestUntriedNodesKeepTheirByteWorkBudget(t *testing.T) {
	const child = "PMDOC_UNTRIED_BYTE_WORK_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 4)
		return
	}
	for writer, node := range map[string]func() *Node{
		"html": func() *Node { return roundTripHTML("<b>\n\n</b>") },
		"code": func() *Node { return roundTripCode("a\n:::x{#a}\nb") },
	} {
		var perByte []float64
		for _, count := range []int{250, 1_000} {
			var inline []*Node
			for range count {
				inline = append(inline, roundTripText("x "), node())
			}
			tree := roundTripDoc(roundTripParagraph(inline...))
			first := firstChoiceSize(t, tree)
			before, started := spellWorkSnapshot(), time.Now()
			spelling, s, missed := spelledWith(t, tree, 0)
			snapshot, took := spellWorkSnapshot().minus(before), time.Since(started)
			work := spellingWork(t, snapshot, s, tree)
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			if len(missed) != 0 || len(spelling.Losses) < count {
				t.Fatalf("%s: Spell() lost %d nodes and misread blocks %v, want a loss of each of %d", writer, len(spelling.Losses), missed, count)
			}
			name := fmt.Sprintf("untried %s", writer)
			requireSpellByteBudget(t, fmt.Sprintf("%s, %d candidates", name, count), first, len(spelling.Markdown), work)
			perByte = append(perByte, workPerByte(first, len(spelling.Markdown), work))
			alonetest.Measured(t, "%s, %d candidates: first=%d final=%d rendered=%d parsed=%d scanned=%d copied=%d total=%d, %v",
				name, count, first, len(spelling.Markdown), work.rendered, work.parsed, work.scanned, work.copied, work.total(), took)
		}
		requireWorkGrowsLinearly(t, "untried "+writer, perByte[0], perByte[1])
	}
}
