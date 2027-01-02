//go:build testhooks

package pmdoc

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

const alignCostWall = 2 * time.Second

//nolint:paralleltest // it holds its uploads' time to a bound, which tests running beside it would stretch.
func TestEachCostShapeAlignsWithinTheBoundAndKeepsTheIDsOfItsUniqueBlocks(t *testing.T) {
	type part func() []*Node
	repeated := func(count int, block func(int) *Node, inserted string) part {
		return func() []*Node {
			var blocks []*Node
			for index := range count {
				if index == count/2 && inserted != "" {
					blocks = append(blocks, paragraph(inserted))
				}
				blocks = append(blocks, block(index))
			}
			return blocks
		}
	}
	copies := func(count int, text string) part {
		return repeated(count, func(int) *Node { return paragraph(text) }, "")
	}
	one := func(text string) part { return copies(1, text) }
	document := func(parts ...part) func() *Node {
		return func() *Node {
			doc := synthDoc()
			for _, blocks := range parts {
				doc.Children = append(doc.Children, blocks()...)
			}
			return doc
		}
	}
	text := func(markdown string) func() *Node { return func() *Node { return recordedWithoutIDs(t, markdown) } }
	namedRows := document(func() []*Node {
		rows := [][]string{{"Name", "Value"}}
		for row := range 2_000 {
			rows = append(rows, []string{fmt.Sprintf("row %d", row), fmt.Sprintf("value %d", row)})
		}
		return []*Node{table(rows...)}
	})
	paragraphs := func(first, last string) func() *Node {
		return document(one(first), copies(6_000, "Same paragraph."), one(last))
	}
	code := func(index int) *Node { return codeBlock(fmt.Sprintf("lang%d", index), "same()") }
	callout := func(index int) *Node {
		return drawnTyped("callout", fmt.Sprintf("c%d", index), nil, paragraph("One body."))
	}
	texts := func(count int) func(int) *Node {
		return func(index int) *Node {
			return paragraph(fmt.Sprintf("P paragraph %d with words of its own.", index%count))
		}
	}
	reversed := func(count int, block func(int) *Node) func(int) *Node {
		return func(index int) *Node { return block(count - 1 - index) }
	}
	same := func(int) *Node { return paragraph("Same paragraph.") }
	colliding := fnvCollidingTexts(t, 256)
	keptTable := func(int) *Node { return table([]string{"A", "B"}, []string{"0", "0"}) }
	editedTable := func(int) *Node { return table([]string{"A", "B"}, []string{"0", "1"}) }
	collision := func(index int) *Node { return paragraph(colliding[index]) }
	short := func(index int) string { return fmt.Sprintf("Short-%05d.", index) }
	shortParagraph := func(index int) *Node { return paragraph(short(index)) }
	tbd := func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return short(index)
	}
	halfReversed := firstHalfReversed(mostShortParagraphs, tbd, "TBD.")
	byIndex := func(at int) float64 { return float64(at) }
	quotedY := func() *Node { return blockquote(paragraph("Y")) }
	descentUpload := func() []*Node {
		blocks := []*Node{quotedY(), paragraph("B"), paragraph("A")}
		for range 5_000 {
			blocks = append(blocks, quotedY(), rule())
		}
		return blocks
	}
	sharedFirst := func(index int) *Node {
		return drawnTyped("callout", fmt.Sprintf("c%d", index), nil, paragraph("X"), paragraph(fmt.Sprintf("A%d", index)))
	}
	sharedLast := func(index int) *Node {
		return drawnTyped("callout", fmt.Sprintf("c%d", index), nil, paragraph(fmt.Sprintf("A%d", index)), paragraph("X"))
	}
	items := func(count int, text string) part {
		return func() []*Node {
			list := bulletList(false)
			for range count {
				list.Children = append(list.Children, listItem(false, paragraph(text)))
			}
			return []*Node{list}
		}
	}
	rows := func(count int, text string) part {
		return func() []*Node {
			return []*Node{table(append([][]string{{"A"}}, slices.Repeat([][]string{{text}}, count)...)...)}
		}
	}
	eitherOf := func(seed uint64) func(int) *Node {
		random := rand.New(rand.NewPCG(seed, 5))
		return func(int) *Node { return paragraph([]string{"a", "b"}[random.IntN(2)]) }
	}
	for _, shape := range []struct {
		name         string
		live, upload func() *Node
		liveObjects  func(int) float64
		timed        bool
		limit        time.Duration
		someUnpaired bool
		fresh        bool
		walks        bool
		keeps        func(index int, text string) bool
	}{
		{name: "a table of 2,000 rows uploaded unchanged", live: namedRows, upload: namedRows},
		{name: "6,000 equal paragraphs whose two unique ends swap", live: paragraphs("Start unique.", "End unique."), upload: paragraphs("End unique.", "Start unique.")},
		{name: "6,000 code blocks of one text in distinct languages, with one paragraph inserted",
			live: document(repeated(6_000, code, "")), upload: document(repeated(6_000, code, "Inserted paragraph.")), timed: true},
		{name: "6,000 code blocks of one text in distinct languages, the first and the last swapped",
			live: document(repeated(6_000, code, "")), upload: document(repeated(6_000, func(index int) *Node {
				switch index {
				case 0:
					return code(6_000 - 1)
				case 6_000 - 1:
					return code(0)
				}
				return code(index)
			}, "")), timed: true},
		{name: "4,000 named callouts of one body, with one paragraph inserted",
			live: document(repeated(4_000, callout, "")), upload: document(repeated(4_000, callout, "Inserted paragraph."))},
		{name: "6,000 unique paragraphs reversed",
			live: document(repeated(6_000, texts(6_000), "")), upload: document(repeated(6_000, reversed(6_000, texts(6_000)), "")), timed: true},
		{name: "6,000 paragraphs of 3,000 texts, each written twice, reversed",
			live: document(repeated(6_000, texts(3_000), "")), upload: document(repeated(6_000, reversed(6_000, texts(3_000)), "")), timed: true, someUnpaired: true},
		{name: "6,000 paragraphs of two texts, with a copy of one inserted in the middle",
			live: document(repeated(6_000, texts(2), "")), upload: document(repeated(6_000, texts(2), TextContent(texts(2)(0)))), timed: true,
			keeps: func(int, string) bool { return true }},
		{name: "as many short unique paragraphs as one upload may hold, reversed",
			live: document(repeated(mostShortParagraphs, shortParagraph, "")), upload: document(repeated(mostShortParagraphs, reversed(mostShortParagraphs, shortParagraph), "")), timed: true},
		{name: "as many short paragraphs as one upload may hold, every tenth TBD., the first half's unique ones reversed, the first written as TBD. and the last changed",
			live: document(repeated(mostShortParagraphs, func(index int) *Node { return paragraph(tbd(index)) }, "")), upload: document(repeated(mostShortParagraphs, func(index int) *Node { return paragraph(halfReversed[index]) }, "")), timed: true, someUnpaired: true,
			keeps: func(index int, text string) bool { return index >= mostShortParagraphs/2 && text == "TBD." }},
		{name: "count tables whose rows repeat, edited past their counts' surplus, a row both a copy and an edit", live: text("Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 2 | 2 |\n| 2 | 0 | 1 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n| 1 | 0 |\n\nUnique words 5 stand here.\n"), upload: text("Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 2 | 1 |\n| 0 | 0 | 2 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 1 |\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n| 1 | 0 |\n\n2\n\nUnique words 5 stand here.\n"),
			keeps: func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "count tables and count lists edited past their counts' surplus, with copies of two counts pasted at the top", live: text("Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 0 |\n| 0 | 0 | 2 |\n| 0 | 1 | 2 |\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n\n- 2\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 0 |\n| 2 | 0 | 0 |\n| 2 | 2 | 2 |\n\nUnique words 9 stand here.\n"), upload: text("0\n\nUnique words 7 stand here.\n\n0\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 0 |\n| 0 | 0 | 2 |\n| 0 | 1 | 2 |\n\n| A | B |\n| --- | --- |\n| 2 | 2 |\n\n- 2\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 2 |\n| 2 | 0 | 0 |\n| 2 | 1 | 2 |\n\nUnique words 9 stand here.\n"),
			someUnpaired: true,
			keeps:        func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "eight copies of a table before 1,000 unique paragraphs reversed, one copy kept and seven edited alike, the unique ends swapped",
			live:   document(one("Alpha unique."), repeated(8, keptTable, ""), repeated(1_000, texts(1_000), ""), one("Omega unique.")),
			upload: document(one("Omega unique."), repeated(1, keptTable, ""), repeated(7, editedTable, ""), repeated(1_000, reversed(6_000, texts(1_000)), ""), one("Alpha unique.")), timed: true},
		{name: "nine copies of a table, one kept and eight edited alike, which spend the readings' whole budget",
			live:   document(one("Alpha unique."), repeated(9, keptTable, ""), one("Omega unique.")),
			upload: document(one("Omega unique."), repeated(1, keptTable, ""), repeated(8, editedTable, ""), one("Alpha unique.")), timed: true, someUnpaired: true},
		{name: "nine copies of a table before 12,000 unique paragraphs reversed, one copy kept and eight edited alike, which pass the coupled blocks one place's loose readings read",
			live:   document(one("Alpha unique."), repeated(9, keptTable, ""), repeated(12_000, texts(12_000), ""), one("Omega unique.")),
			upload: document(one("Omega unique."), repeated(1, keptTable, ""), repeated(8, editedTable, ""), repeated(12_000, reversed(12_000, texts(12_000)), ""), one("Alpha unique.")),
			timed:  true, someUnpaired: true},
		{name: "count lists and count tables edited, two copies of a count pasted at the top", live: text("Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 0\n\n  Unique words 5 stand here.\n\n- 2\n\n  Unique words 6 stand here.\n\n- 2\n\n  Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 0 |\n| 2 | 0 | 2 |\n| 1 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n| 0 | 0 | 1 |\n| 1 | 2 | 1 |\n\nUnique words 8 stand here.\n"), upload: text("Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 0\n\n  Unique words 5 stand here.\n\n- 0\n\n  Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 0 |\n| 0 | 0 | 2 |\n| 1 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n| 0 | 0 | 1 |\n| 0 | 2 | 1 |\n\n2\n\nUnique words 8 stand here.\n\n2\n"),
			someUnpaired: true,
			keeps:        func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "4,000 paragraphs of one text, each holding an object-valued attribute of its own that the upload drops",
			live: document(repeated(4_000, same, "")), upload: document(repeated(4_000, same, "")), liveObjects: byIndex, timed: true, fresh: true},
		{name: "256 paragraphs of equal-length texts of one unkeyed FNV-1a hash, with one paragraph inserted",
			live: document(repeated(256, collision, "")), upload: document(repeated(256, collision, "Inserted paragraph.")), timed: true},
		{name: "two unique paragraphs and one quote nesting 15,000 equal paragraphs, uploaded as the paragraphs swapped among 5,001 quotes of another paragraph",
			live: func() *Node {
				return synthDoc(paragraph("A"), paragraph("B"), blockquote(blockquote(copies(15_000, "X")()...)))
			}, upload: document(descentUpload), timed: true, someUnpaired: true, walks: true},
		{name: "4,000 named callouts each holding one shared paragraph and one of its own, each uploaded with the two swapped",
			live: document(repeated(4_000, sharedFirst, "")), upload: document(repeated(4_000, sharedLast, "")), timed: true, someUnpaired: true, walks: true},
		{name: "4,096 equal paragraphs uploaded as 8,192 equal ones of another text",
			live: document(copies(4_096, "Old.")), upload: document(copies(8_192, "New.")), timed: true, limit: 5 * time.Second, someUnpaired: true},
		{name: "1,600 equal paragraphs uploaded as 3,200 equal ones of another text, whose grid the budget only just holds",
			live: document(copies(1_600, "Old.")), upload: document(copies(3_200, "New."))},
		{name: "3,200 paragraphs of two texts in random order uploaded as 9,792 of the same two, the slowest shape found",
			live: document(repeated(3_200, eitherOf(1), "")), upload: document(repeated(9_792, eitherOf(2), "")), someUnpaired: true, walks: true},
		{name: "4,096 equal list items uploaded as 8,192 equal ones of another text",
			live: document(items(4_096, "Old.")), upload: document(items(8_192, "New.")), timed: true, someUnpaired: true},
		{name: "4,096 equal table rows uploaded as 8,190 equal ones of another text",
			live: document(rows(4_096, "Old.")), upload: document(rows(8_190, "New.")), timed: true, someUnpaired: true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			live, next := alignCostTree(t, shape.live(), shape.liveObjects), shape.upload()
			written := writtenBlockIDs(next)
			visits := &readingWalks{}
			started := time.Now()
			alignment := alignProbedForTest(live, next, written, alignBudget, alignOptions{walks: visits})
			took := time.Since(started)
			blocks := len(blockPaths(live))
			t.Logf("%d live blocks, %d paired: readings charged %d of %d, fell back %t, %v; the walks visited %d blocks for %d units charged to them",
				blocks, len(alignment.pairs), alignment.charged, alignBudget, alignment.fellBack, took, visits.visited, visits.charged)
			if failure := walkFailure(visits, shape.walks); failure != "" {
				t.Error(failure)
			}
			if !shape.someUnpaired && len(alignment.pairs) != blocks {
				t.Errorf("the alignment pairs %d of the %d live blocks, want each", len(alignment.pairs), blocks)
			}
			requireUniqueBlocksKeepTheirIDs(t, live, next, alignment)
			if shape.keeps != nil {
				if alignment.fellBack {
					t.Errorf("the alignment fell back, having charged %d", alignment.charged)
				}
				lost, kept := 0, 0
				for index, block := range live.Children {
					if !shape.keeps(index, TextContent(block)) {
						continue
					}
					if pair, paired := alignment.pairs[block]; paired && pair.carry != nil {
						kept++
					} else if lost++; lost <= 3 {
						t.Errorf("live block %d %q does not carry its id", index, TextContent(block))
					}
				}
				if lost > 0 || kept == 0 {
					t.Errorf("%d of the %d blocks the shape names lose their id", lost, lost+kept)
				}
			}
			if shape.fresh {
				kept, away := 0, 0
				for _, pair := range alignment.pairs {
					if pair.carry != nil {
						kept++
					}
					if !pair.standsIn {
						away++
					}
				}
				if kept > 0 || away > 0 {
					t.Errorf("%d of the %d live blocks carry their id and %d do not stand in, want none of either", kept, blocks, away)
				}
			}
			if limit := cmp.Or(shape.limit, alignCostWall); shape.timed && took > limit {
				t.Errorf("the alignment took %v, want at most %v", took, limit)
			}
		})
	}
}

func TestTheSearchOfAChangedShapeTakesAtMostFourTimesTheStepsOfTheUnchangedOne(t *testing.T) {
	t.Parallel()
	for _, shape := range []alignSample{
		{name: "4,096 equal lines, all replaced", live: shortcutLines(4_096, shortcutText("a")), upload: shortcutLines(4_096, shortcutText("b"))},
		{name: "32 rows, each with its status line changed", live: shortcutRows(32, shortcutText("Status: open")), upload: shortcutRows(32, shortcutText("Status: done"))},
		{name: "256 rows, each with its status line changed", live: shortcutRows(256, shortcutText("Status: open")), upload: shortcutRows(256, shortcutText("Status: done"))},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			steps := func(over *Node, options alignOptions) int {
				live, next := alignSample{shape.name, over, shape.upload}.trees()
				return alignProbedForTest(live, next, writtenBlockIDs(next), alignBudget, options).charged
			}
			changed, unchanged := steps(shape.live, alignOptions{}), steps(shape.upload, alignOptions{noCertainPairs: true})
			t.Logf("the search over the live document took %d steps, over the same text %d", changed, unchanged)
			if changed > 4*unchanged {
				t.Errorf("the search over the live document took %d steps, more than four times the %d over the same text without its certain pairs", changed, unchanged)
			}
		})
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestAnUploadOfManyTiedReadingsAllocatesAtMostTwiceWhatOneOfTwoDoes(t *testing.T) {
	quoted := blockquote()
	for index := range 10_000 {
		quoted.Children = append(quoted.Children, paragraph(fmt.Sprintf("Unique paragraph %d.", index)))
	}
	document := func(same int, before, after []*Node) *Node {
		copies := shortcutCopies(same, shortcutText("Same."))
		return synthDoc(slices.Concat([]*Node{cloneNode(quoted), paragraph("Start unique.")}, before, copies, after, []*Node{paragraph("End unique.")})...)
	}
	allocated := func(copies int) uint64 {
		t.Helper()
		live := alignCostTree(t, document(copies, []*Node{heading(2, "Alpha x"), heading(2, "Beta y")}, nil), nil)
		next := document(copies/2, nil, []*Node{heading(2, "Gamma u"), heading(2, "Delta v")})
		written := writtenBlockIDs(next)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		alignment := alignForTest(live, next, written, alignBudget)
		runtime.ReadMemStats(&after)
		if alignment.fellBack {
			t.Fatalf("the upload of %d equal paragraphs as %d fell back, having charged %d", copies, copies/2, alignment.charged)
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	few, many := allocated(2), allocated(8)
	t.Logf("two equal paragraphs: %d bytes; eight: %d bytes", few, many)
	if many > 2*few {
		t.Errorf("the upload of eight equal paragraphs as four allocated %d bytes, more than twice the %d of two as one", many, few)
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestSmallAmbiguousPartsShareTheUploadsSearchStorage(t *testing.T) {
	fixed := shortcutCopies(10_000, func(index int) string { return fmt.Sprintf("Unique filler %d.", index) })
	allocated := func(parts int) uint64 {
		t.Helper()
		beforeEdit, next := synthDoc(slices.Clone(fixed)...), cloneNode(synthDoc(fixed...))
		for index := range parts {
			same := fmt.Sprintf("Repeated in part %d.", index)
			id := fmt.Sprintf("part-%d", index)
			beforeEdit.Children = append(beforeEdit.Children, drawnTyped("callout", id, nil, paragraph(same), paragraph(same)))
			next.Children = append(next.Children, drawnTyped("callout", id, nil, paragraph(same), paragraph(fmt.Sprintf("Edited in part %d.", index))))
		}
		live := alignCostTree(t, beforeEdit, nil)
		written := writtenBlockIDs(next)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		alignment := alignForTest(live, next, written, alignBudget)
		runtime.ReadMemStats(&after)
		if alignment.fellBack || alignment.degraded > 0 {
			t.Fatalf("%d small ambiguous parts fell back or degraded: fallback %t, degraded %d", parts, alignment.fellBack, alignment.degraded)
		}
		for index := range parts {
			held := live.Children[10_000+index].Children
			uploaded := next.Children[10_000+index].Children
			if pair := alignment.pairs[held[0]]; pair.carry != uploaded[0] || pair.standsIn {
				t.Fatalf("part %d's first copy carries to %p and stands in %t, want %p and no stand-in", index, pair.carry, pair.standsIn, uploaded[0])
			}
			if pair := alignment.pairs[held[1]]; pair.carry != nil || pair.standsIn {
				t.Fatalf("part %d's second copy carries or stands in", index)
			}
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	one, many := allocated(1), allocated(64)
	t.Logf("one ambiguous part: %d bytes; 64: %d bytes", one, many)
	if many > 2*one {
		t.Errorf("64 small ambiguous parts allocated %d bytes, more than twice the %d of one", many, one)
	}
}

func TestAnEditedTableWaitsForTheLooseReadBeforeItStandsIn(t *testing.T) {
	t.Parallel()
	live := alignCostTree(t, recordedWithoutIDs(t, "Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n- 0\n\n  Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 0 |\n| 0 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 2 | 0 |\n\nUnique words 5 stand here.\n"), nil)
	next := recordedWithoutIDs(t, "2\n\nUnique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n- 0\n\n  Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 1 |\n| 0 | 0 | 1 |\n\n1\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 1 | 0 |\n\nUnique words 5 stand here.\n")
	written := writtenBlockIDs(next)
	table := live.Children[2]
	phase := func(got *alignedUpload, name readingPhase) (alignedPhase, bool) {
		for _, part := range got.parts {
			if slices.Contains(part.live, table) {
				for _, read := range part.phases {
					if read.name == name {
						return read, true
					}
				}
			}
		}
		return alignedPhase{}, false
	}
	looseDone := func(budget int) bool {
		read, ok := phase(alignForTest(live, next, written, budget), readingPhaseLoose)
		return ok && read.complete
	}
	if !looseDone(alignBudget) {
		t.Fatal("the table's loose read does not finish at the code's budget")
	}
	low, high := 0, alignBudget
	for low+1 < high {
		if mid := low + (high-low)/2; looseDone(mid) {
			high = mid
		} else {
			low = mid
		}
	}
	alignment := alignForTest(live, next, written, low)
	strict, _ := phase(alignment, readingPhaseStrict)
	loose, read := phase(alignment, readingPhaseLoose)
	if !strict.complete || !read || loose.complete {
		t.Fatalf("at budget %d the table's part reads strict %+v and loose %+v (read %t), want strict complete and loose past its share", low, strict, loose, read)
	}
	pair := alignment.pairs[table]
	if pair.next != next.Children[3] || pair.carry != next.Children[3] || pair.standsIn || !alignment.unread[table] {
		t.Errorf("the edited table pairs as %+v, unread %t, want its id but no stand-in while the loose read is unfinished", pair, alignment.unread[table])
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestAnUploadWhoseLinksPassTheBudgetAllocatesNoneOfThem(t *testing.T) {
	document := func(first, middle, last string) *Node {
		equal := func() []*Node { return shortcutCopies(3_000, shortcutText("Same.")) }
		return synthDoc(slices.Concat([]*Node{paragraph(first)}, equal(), []*Node{paragraph(middle)}, equal(), []*Node{paragraph(last)})...)
	}
	live := alignCostTree(t, document("Start unique.", "Middle unique.", "End unique."), nil)
	allocated := func(next *Node) uint64 {
		t.Helper()
		written := writtenBlockIDs(next)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		alignForTest(live, next, written, alignBudget)
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	unchanged := allocated(document("Start unique.", "Middle unique.", "End unique."))
	reversed := allocated(document("End unique.", "Middle unique.", "Start unique."))
	t.Logf("reuploaded unchanged: %d bytes; with the unique blocks reversed: %d bytes", unchanged, reversed)
	if reversed > 2*unchanged {
		t.Errorf("the upload with the unique blocks reversed allocated %d bytes, more than twice the %d of the unchanged reupload", reversed, unchanged)
	}
}

func requireUniqueBlocksKeepTheirIDs(t *testing.T, live, next *Node, alignment *alignedUpload) {
	t.Helper()
	counts := map[string][2]int{}
	uploaded := map[string]*Node{}
	contents := map[*Node]string{}
	for side, tree := range []*Node{live, next} {
		for block := range blockPaths(tree) {
			content := alignCostContent(t, block)
			contents[block] = content
			count := counts[content]
			count[side]++
			counts[content] = count
			if side == 1 {
				uploaded[content] = block
			}
		}
	}
	unique, lost := 0, 0
	for block := range blockPaths(live) {
		content := contents[block]
		if counts[content] != [2]int{1, 1} {
			continue
		}
		unique++
		if pair, paired := alignment.pairs[block]; !paired || pair.carry != uploaded[content] {
			if lost++; lost <= 3 {
				t.Errorf("the live %s %q of unique content does not carry its id to the uploaded block of that content (paired %t)",
					block.Type, TextContent(block), paired)
			}
		}
	}
	if lost > 0 {
		t.Errorf("%d of the %d live blocks of unique content lose their id", lost, unique)
	}
}

func alignCostContent(t *testing.T, block *Node) string {
	t.Helper()
	clone := cloneNode(block)
	Walk(clone, func(node *Node) bool {
		node.SetID("id")
		return true
	})
	encoded, err := clone.JSON()
	if err != nil {
		t.Fatalf("encode a %s: %v", block.Type, err)
	}
	return string(encoded)
}

const mostShortParagraphs = MaxDocumentElements / 4

func firstHalfReversed(count int, text func(int) string, repeated string) []string {
	texts := make([]string, count)
	for index := range texts {
		texts[index] = text(index)
	}
	upload := slices.Clone(texts)
	var places []int
	for index, text := range texts[:count/2] {
		if text != repeated {
			places = append(places, index)
		}
	}
	for at, place := range places {
		upload[place] = texts[places[len(places)-1-at]]
	}
	upload[0], upload[count-1] = repeated, texts[count-1]+"Changed."
	return upload
}

func alignCostTree(t *testing.T, tree *Node, object func(int) float64) *Node {
	t.Helper()
	tree = cloneNode(tree)
	EnsureBlockIDs(tree)
	if object == nil {
		return StripAnchorMarks(tree)
	}
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	writeUpdate(t, doc, frag, tree)
	doc.Transact(func(txn *crdt.Transaction) {
		for index, child := range frag.Children() {
			if paragraph, ok := child.(*crdt.YXmlElement); ok && paragraph.NodeName == "paragraph" {
				paragraph.SetAttributeValue(txn, "zz", map[string]any{"n": object(index)})
			}
		}
	})
	stored := crdt.New()
	if err := crdt.ApplyUpdateV1(stored, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	live, err := Read(stored.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateReadDocument(live); err != nil {
		t.Fatalf("the document whose paragraphs hold object-valued attributes is refused: %v", err)
	}
	held := 0
	for _, paragraph := range live.Children {
		if _, object := paragraph.Attrs.carried["zz"].(map[string]any); object {
			held++
		}
	}
	if held != len(live.Children) {
		t.Fatalf("%d of the %d paragraphs read back hold an object-valued zz", held, len(live.Children))
	}
	return StripAnchorMarks(live)
}

func fnvCollidingTexts(t *testing.T, count int) []string {
	t.Helper()
	texts := crafted.FNVCollidingTexts()
	if count > len(texts) {
		t.Fatalf("the fixture holds %d texts, not %d", len(texts), count)
	}
	texts = texts[:count]
	var want uint64
	for index := range texts {
		hash := fnv.New64a()
		hash.Write([]byte("text\xff\x00" + texts[index]))
		if index == 0 {
			want = hash.Sum64()
		} else if got := hash.Sum64(); got != want {
			t.Fatalf("text %d %q hashes to %x, text 0 %q to %x", index, texts[index], got, texts[0], want)
		}
	}
	return texts
}
