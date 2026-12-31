//go:build testhooks

package pmdoc

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

const alignCostWall = 2 * time.Second

//nolint:paralleltest // it holds its uploads' time to a bound, which tests running beside it would stretch.
func TestEachCostShapeAlignsWithinTheBoundAndKeepsTheIDsOfItsUniqueBlocks(t *testing.T) {
	var table strings.Builder
	table.WriteString("| Name | Value |\n| --- | --- |\n")
	for row := range 2_000 {
		fmt.Fprintf(&table, "| row %d | value %d |\n", row, row)
	}
	repeated := func(count int, block func(int) string, inserted string) string {
		var markdown strings.Builder
		for index := range count {
			if index == count/2 && inserted != "" {
				markdown.WriteString(inserted + "\n\n")
			}
			markdown.WriteString(block(index) + "\n\n")
		}
		return markdown.String()
	}
	paragraphs := func(first, last string) string {
		return first + "\n\n" + repeated(6_000, func(int) string { return "Same paragraph." }, "") + last + "\n"
	}
	code := func(index int) string { return fmt.Sprintf("```lang%d\nsame()\n```", index) }
	callout := func(index int) string { return fmt.Sprintf(":::callout{#c%d}\nOne body.\n:::", index) }
	text := func(texts int) func(int) string {
		return func(index int) string { return fmt.Sprintf("P paragraph %d with words of its own.", index%texts) }
	}
	reversed := func(block func(int) string) func(int) string {
		return func(index int) string { return block(6_000 - 1 - index) }
	}
	same := func(int) string { return "Same paragraph." }
	colliding := fnvCollidingTexts(t, 256)
	keptTable, editedTable := "| A | B |\n| --- | --- |\n| 0 | 0 |\n\n", "| A | B |\n| --- | --- |\n| 0 | 1 |\n\n"
	collision := func(index int) string { return colliding[index] }
	most := mostShortParagraphs(t)
	short := func(index int) string { return fmt.Sprintf("Short-%05d.", index) }
	shortReversed := func(index int) string { return short(most - 1 - index) }
	tbd := func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return short(index)
	}
	halfReversed := firstHalfReversed(most, tbd, "TBD.")
	byIndex := func(at int) float64 { return float64(at) }
	var descent, descentUpload, named, swapped strings.Builder
	descent.WriteString("A\n\nB\n\n")
	for index := range 15_000 {
		if index > 0 {
			descent.WriteString("> >\n")
		}
		descent.WriteString("> > X\n")
	}
	descentUpload.WriteString("> Y\n\nB\n\nA\n\n")
	for range 5_000 {
		descentUpload.WriteString("> Y\n\n***\n\n")
	}
	for index := range 4_000 {
		fmt.Fprintf(&named, ":::callout{#c%d kind=\"note\" title=\"\"}\nX\n\nA%d\n:::\n\n", index, index)
		fmt.Fprintf(&swapped, ":::callout{#c%d kind=\"note\" title=\"\"}\nA%d\n\nX\n:::\n\n", index, index)
	}
	copies := func(count int, block string) string { return strings.Repeat(block, count) }
	rows := func(count int, row string) string { return "| A |\n| --- |\n" + copies(count, row) }
	eitherOf := func(seed uint64) func(int) string {
		random := rand.New(rand.NewPCG(seed, 5))
		return func(int) string { return []string{"a", "b"}[random.IntN(2)] }
	}
	for _, shape := range []struct {
		name         string
		live, upload string
		liveObjects  func(int) float64
		timed        bool
		limit        time.Duration
		someUnpaired bool
		fresh        bool
		walks        bool
		keeps        func(index int, text string) bool
	}{
		{name: "a table of 2,000 rows uploaded unchanged", live: table.String(), upload: table.String()},
		{name: "6,000 equal paragraphs whose two unique ends swap", live: paragraphs("Start unique.", "End unique."), upload: paragraphs("End unique.", "Start unique.")},
		{name: "6,000 code blocks of one text in distinct languages, with one paragraph inserted",
			live: repeated(6_000, code, ""), upload: repeated(6_000, code, "Inserted paragraph."), timed: true},
		{name: "6,000 code blocks of one text in distinct languages, the first and the last swapped",
			live: repeated(6_000, code, ""), upload: repeated(6_000, func(index int) string {
				switch index {
				case 0:
					return code(6_000 - 1)
				case 6_000 - 1:
					return code(0)
				}
				return code(index)
			}, ""), timed: true},
		{name: "4,000 named callouts of one body, with one paragraph inserted",
			live: repeated(4_000, callout, ""), upload: repeated(4_000, callout, "Inserted paragraph.")},
		{name: "6,000 unique paragraphs reversed",
			live: repeated(6_000, text(6_000), ""), upload: repeated(6_000, reversed(text(6_000)), ""), timed: true},
		{name: "6,000 paragraphs of 3,000 texts, each written twice, reversed",
			live: repeated(6_000, text(3_000), ""), upload: repeated(6_000, reversed(text(3_000)), ""), timed: true, someUnpaired: true},
		{name: "6,000 paragraphs of two texts, with a copy of one inserted in the middle",
			live: repeated(6_000, text(2), ""), upload: repeated(6_000, text(2), text(2)(0)), timed: true,
			keeps: func(int, string) bool { return true }},
		{name: "as many short unique paragraphs as one upload may hold, reversed",
			live: repeated(most, short, ""), upload: repeated(most, shortReversed, ""), timed: true},
		{name: "as many short paragraphs as one upload may hold, every tenth TBD., the first half's unique ones reversed, the first written as TBD. and the last changed",
			live: repeated(most, tbd, ""), upload: repeated(most, func(index int) string { return halfReversed[index] }, ""), timed: true, someUnpaired: true,
			keeps: func(index int, text string) bool { return index >= most/2 && text == "TBD." }},
		{name: "count tables whose rows repeat, edited past their counts' surplus, a row both a copy and an edit", live: "Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 2 | 2 |\n| 2 | 0 | 1 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n| 1 | 0 |\n\nUnique words 5 stand here.\n", upload: "Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 1 |\n| 2 | 2 | 1 |\n| 0 | 0 | 2 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 1 |\n\n| A | B |\n| --- | --- |\n| 1 | 1 |\n| 1 | 0 |\n\n2\n\nUnique words 5 stand here.\n",
			keeps: func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "count tables and count lists edited past their counts' surplus, with copies of two counts pasted at the top", live: "Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 0 |\n| 0 | 0 | 2 |\n| 0 | 1 | 2 |\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n\n- 2\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 0 |\n| 2 | 0 | 0 |\n| 2 | 2 | 2 |\n\nUnique words 9 stand here.\n", upload: "0\n\nUnique words 7 stand here.\n\n0\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 0 |\n| 0 | 0 | 2 |\n| 0 | 1 | 2 |\n\n| A | B |\n| --- | --- |\n| 2 | 2 |\n\n- 2\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 2 |\n| 2 | 0 | 0 |\n| 2 | 1 | 2 |\n\nUnique words 9 stand here.\n",
			someUnpaired: true,
			keeps:        func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "eight copies of a table before 1,000 unique paragraphs reversed, one copy kept and seven edited alike, the unique ends swapped",
			live:   "Alpha unique.\n\n" + strings.Repeat(keptTable, 8) + repeated(1_000, text(1_000), "") + "Omega unique.\n",
			upload: "Omega unique.\n\n" + keptTable + strings.Repeat(editedTable, 7) + repeated(1_000, reversed(text(1_000)), "") + "Alpha unique.\n", timed: true},
		{name: "nine copies of a table, one kept and eight edited alike, which spend the readings' whole budget",
			live:   "Alpha unique.\n\n" + strings.Repeat(keptTable, 9) + "Omega unique.\n",
			upload: "Omega unique.\n\n" + keptTable + strings.Repeat(editedTable, 8) + "Alpha unique.\n", timed: true, someUnpaired: true},
		{name: "nine copies of a table before 12,000 unique paragraphs reversed, one copy kept and eight edited alike, which pass the coupled blocks one place's loose readings read",
			live:   "Alpha unique.\n\n" + strings.Repeat(keptTable, 9) + repeated(12_000, text(12_000), "") + "Omega unique.\n",
			upload: "Omega unique.\n\n" + keptTable + strings.Repeat(editedTable, 8) + repeated(12_000, func(index int) string { return text(12_000)(12_000 - 1 - index) }, "") + "Alpha unique.\n",
			timed:  true, someUnpaired: true},
		{name: "count lists and count tables edited, two copies of a count pasted at the top", live: "Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 0\n\n  Unique words 5 stand here.\n\n- 2\n\n  Unique words 6 stand here.\n\n- 2\n\n  Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 1 | 0 |\n| 2 | 0 | 2 |\n| 1 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n| 0 | 0 | 1 |\n| 1 | 2 | 1 |\n\nUnique words 8 stand here.\n", upload: "Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n\n- 1\n\n  Unique words 4 stand here.\n\n- 0\n\n  Unique words 5 stand here.\n\n- 0\n\n  Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 0 |\n| 0 | 0 | 2 |\n| 1 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 0 | 0 |\n| 0 | 0 | 1 |\n| 0 | 2 | 1 |\n\n2\n\nUnique words 8 stand here.\n\n2\n",
			someUnpaired: true,
			keeps:        func(_ int, text string) bool { return strings.HasPrefix(text, "Unique words") }},
		{name: "4,000 paragraphs of one text, each holding an object-valued attribute of its own that the upload drops",
			live: repeated(4_000, same, ""), upload: repeated(4_000, same, ""), liveObjects: byIndex, timed: true, fresh: true},
		{name: "256 paragraphs of equal-length texts of one unkeyed FNV-1a hash, with one paragraph inserted",
			live: repeated(256, collision, ""), upload: repeated(256, collision, "Inserted paragraph."), timed: true},
		{name: "two unique paragraphs and one quote nesting 15,000 equal paragraphs, uploaded as the paragraphs swapped among 5,001 quotes of another paragraph",
			live: descent.String(), upload: descentUpload.String(), timed: true, someUnpaired: true, walks: true},
		{name: "4,000 named callouts each holding one shared paragraph and one of its own, each uploaded with the two swapped",
			live: named.String(), upload: swapped.String(), timed: true, someUnpaired: true, walks: true},
		{name: "4,096 equal paragraphs uploaded as 8,192 equal ones of another text",
			live: copies(4_096, "Old.\n\n"), upload: copies(8_192, "New.\n\n"), timed: true, limit: 5 * time.Second, someUnpaired: true},
		{name: "1,600 equal paragraphs uploaded as 3,200 equal ones of another text, whose grid the budget only just holds",
			live: copies(1_600, "Old.\n\n"), upload: copies(3_200, "New.\n\n")},
		{name: "3,200 paragraphs of two texts in random order uploaded as 9,792 of the same two, the slowest shape found",
			live: repeated(3_200, eitherOf(1), ""), upload: repeated(9_792, eitherOf(2), ""), someUnpaired: true, walks: true},
		{name: "4,096 equal list items uploaded as 8,192 equal ones of another text",
			live: copies(4_096, "- Old.\n"), upload: copies(8_192, "- New.\n"), timed: true, someUnpaired: true},
		{name: "4,096 equal table rows uploaded as 8,190 equal ones of another text",
			live: rows(4_096, "| Old. |\n"), upload: rows(8_190, "| New. |\n"), timed: true, someUnpaired: true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			live := alignCostTree(t, shape.live, shape.liveObjects)
			next, err := parseUnstamped(shape.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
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

// The base is not in this package, so each shape is held against the same text uploaded over itself, whose blocks
// all pair with no search; the service's cost test holds the shapes to twice the base.
//
//nolint:paralleltest // it holds a write parse's time to twice another parse's, which tests running beside it would stretch.
func TestAWriteParseOfAReadingsSearchShapeTakesAtMostTwiceAnUnchangedReupload(t *testing.T) {
	for _, shape := range []struct{ name, live, upload string }{
		{name: "4,096 equal lines, all replaced", live: shortcutLines(4_096, shortcutText("a")), upload: shortcutLines(4_096, shortcutText("b"))},
		{name: "32 rows, each with its status line changed", live: shortcutRows(32, shortcutText("Status: open")), upload: shortcutRows(32, shortcutText("Status: done"))},
		{name: "256 rows, each with its status line changed", live: shortcutRows(256, shortcutText("Status: open")), upload: shortcutRows(256, shortcutText("Status: done"))},
	} {
		t.Run(shape.name, func(t *testing.T) {
			parsed := func(markdown string) *Node {
				tree, err := ParseForWrite(markdown, nil)
				if err != nil {
					t.Fatal(err)
				}
				return tree
			}
			live, same := parsed(shape.live), parsed(shape.upload)
			parse := func(over *Node) time.Duration {
				started := time.Now()
				if _, err := ParseForWrite(shape.upload, over); err != nil {
					t.Fatal(err)
				}
				return time.Since(started)
			}
			written, unchanged := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
			for range 5 {
				written, unchanged = min(written, parse(live)), min(unchanged, parse(same))
			}
			t.Logf("the write parse over the live document took %v, over the same text %v", written, unchanged)
			if written > 2*unchanged {
				t.Errorf("the write parse over the live document took %v, more than twice the %v of the same text uploaded unchanged", written, unchanged)
			}
		})
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestAnUploadOfManyTiedReadingsAllocatesAtMostTwiceWhatOneOfTwoDoes(t *testing.T) {
	var quoted strings.Builder
	for index := range 10_000 {
		fmt.Fprintf(&quoted, "> Unique paragraph %d.\n>\n", index)
	}
	allocated := func(copies int) uint64 {
		t.Helper()
		same := strings.Repeat("Same.\n\n", copies)
		kept := strings.Repeat("Same.\n\n", copies/2)
		live := alignCostTree(t, quoted.String()+"\nStart unique.\n\n## Alpha x\n\n## Beta y\n\n"+same+"End unique.\n", nil)
		next, err := parseUnstamped(quoted.String()+"\nStart unique.\n\n"+kept+"## Gamma u\n\n## Delta v\n\nEnd unique.\n", NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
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
	var fixed strings.Builder
	for index := range 10_000 {
		fmt.Fprintf(&fixed, "Unique filler %d.\n\n", index)
	}
	allocated := func(parts int) uint64 {
		t.Helper()
		var beforeText, afterText strings.Builder
		beforeText.WriteString(fixed.String())
		afterText.WriteString(fixed.String())
		for index := range parts {
			same := fmt.Sprintf("Repeated in part %d.", index)
			id := fmt.Sprintf("part-%d", index)
			beforeText.WriteString(alignRowCallout(id, same, same) + "\n\n")
			afterText.WriteString(alignRowCallout(id, same, fmt.Sprintf("Edited in part %d.", index)) + "\n\n")
		}
		live := alignCostTree(t, beforeText.String(), nil)
		next, err := parseUnstamped(afterText.String(), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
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
	live := alignCostTree(t, "Unique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n- 0\n\n  Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 0 |\n| 0 | 0 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 2 | 0 |\n\nUnique words 5 stand here.\n", nil)
	next, err := parseUnstamped("2\n\nUnique words 2 stand here.\n\n- 2\n\n  Unique words 3 stand here.\n- 0\n\n  Unique words 4 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 1 | 1 |\n| 0 | 0 | 1 |\n\n1\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 1 | 0 |\n\nUnique words 5 stand here.\n", NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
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
	equal := strings.Repeat("Same.\n\n", 3_000)
	document := func(first, middle, last string) string {
		return first + "\n\n" + equal + middle + "\n\n" + equal + last + "\n"
	}
	live := alignCostTree(t, document("Start unique.", "Middle unique.", "End unique."), nil)
	allocated := func(markdown string) uint64 {
		t.Helper()
		next, err := parseUnstamped(markdown, NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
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

func mostShortParagraphs(t *testing.T) int {
	t.Helper()
	measure := func(count int) DocumentSize {
		var markdown strings.Builder
		for index := range count {
			fmt.Fprintf(&markdown, "Short-%05d.\n\n", index)
		}
		return MeasureDocument(markdown.String())
	}
	one, two := measure(1), measure(2)
	elements, bytes := two.Elements-one.Elements, two.Bytes-one.Bytes
	most := min((MaxDocumentElements-(one.Elements-elements))/elements, (MaxDocumentBytes-(one.Bytes-bytes))/bytes)
	if size := measure(most); size.Bytes > MaxDocumentBytes || size.TooHeavy() {
		t.Fatalf("%d short paragraphs measure %+v, past what one upload may send", most, size)
	}
	return most
}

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

func alignCostTree(t *testing.T, markdown string, object func(int) float64) *Node {
	t.Helper()
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if object == nil {
		return StripAnchorMarks(parsed)
	}
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	writeUpdate(t, doc, frag, parsed)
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
