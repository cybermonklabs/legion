package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func alignedComplete(got *alignedUpload) bool {
	return got.prepared && !got.fellBack && got.degraded == 0
}

func readingSetsDiffer(got, want *readingSet) string {
	switch {
	case got == nil && want == nil:
		return ""
	case got == nil || want == nil:
		return fmt.Sprintf("holds a reading %t, where the whole search holds one %t", got != nil, want != nil)
	}
	if got.found != want.found || got.unchanged != want.unchanged || got.edits != want.edits || got.moves != want.moves ||
		got.carried != want.carried || got.adjacent != want.adjacent || !slices.Equal(got.agreed, want.agreed) ||
		!slices.Equal(got.keptUnchanged, want.keptUnchanged) || !slices.Equal(got.inEveryRun, want.inEveryRun) ||
		!slices.Equal(got.chosen, want.chosen) || !slices.Equal(got.fixed, want.fixed) {
		return fmt.Sprintf("reads %+v, where the whole search reads %+v", *got, *want)
	}
	return ""
}

func alignedReadingsDiffer(got, whole *alignedUpload) string {
	for _, part := range whole.parts {
		at := slices.IndexFunc(got.parts, func(other alignedPart) bool { return other.id == part.id })
		if at < 0 {
			return fmt.Sprintf("part %d of the whole search is missing", part.id)
		}
		if failure := readingSetsDiffer(got.parts[at].strict, part.strict); failure != "" {
			return fmt.Sprintf("part %d's strict search %s", part.id, failure)
		}
		for _, phase := range part.phases {
			held := slices.IndexFunc(got.parts[at].phases, func(other alignedPhase) bool { return other.name == phase.name })
			if held < 0 {
				return fmt.Sprintf("part %d has no %s phase, where the whole search has one", part.id, phase.name)
			}
			if failure := readingSetsDiffer(got.parts[at].phases[held].reading, phase.reading); failure != "" {
				return fmt.Sprintf("part %d's %s search %s", part.id, phase.name, failure)
			}
		}
	}
	return ""
}

func shortcutsDiffer(trees func() (live, next *Node), budget int) (failure string, compared, shortened bool) {
	run := func(options alignOptions) *alignedUpload {
		live, next := trees()
		return alignProbedForTest(live, next, writtenBlockIDs(next), budget, options)
	}
	whole := run(alignOptions{noShortcuts: true})
	if !alignedComplete(whole) {
		return "", false, false
	}
	walks := &readingWalks{}
	got := run(alignOptions{walks: walks})
	switch {
	case !alignedComplete(got):
		return fmt.Sprintf("with headroom of %d units the shortened search did not complete, where the whole search completed in %d", budget, whole.charged), true, false
	case walks.overdrawn > 0:
		return fmt.Sprintf("the walks visited %d blocks past their charge, of %d visited for %d charged", walks.overdrawn, walks.visited, walks.charged), true, false
	}
	failure = alignedPairsDiffer(got, whole)
	if failure == "" {
		failure = alignedReadingsDiffer(got, whole)
	}
	return failure, true, got.charged != whole.charged
}

func shortcutLines(count int, text func(int) string) string {
	var markdown strings.Builder
	markdown.WriteString("Kept.\n\n")
	for at := range count {
		fmt.Fprintf(&markdown, "%s\n\n", text(at))
	}
	return markdown.String()
}

func shortcutRows(count int, status func(int) string) string {
	var markdown strings.Builder
	for row := range count {
		fmt.Fprintf(&markdown, "Row %d\n\n%s\n\n", row, status(row))
	}
	return markdown.String()
}

func shortcutText(text string) func(int) string { return func(int) string { return text } }

func shortcutSplit(at int, before, after string) func(int) string {
	return func(index int) string {
		if index < at {
			return before
		}
		return after
	}
}

func shortcutRandomPair(seed uint64) (live, upload string) {
	rng := rand.New(rand.NewPCG(seed, 11))
	var blocks []string
	unique := 0
	for range 3 + rng.IntN(7) {
		switch roll := rng.IntN(10); {
		case roll < 4:
			blocks = append(blocks, fmt.Sprintf("U%d", unique))
			unique++
		case roll < 7:
			blocks = append(blocks, "a")
		case roll < 9:
			blocks = append(blocks, "b")
		default:
			blocks = append(blocks, "- a\n- b")
		}
	}
	next := slices.Clone(blocks)
	for range 1 + rng.IntN(4) {
		at := rng.IntN(len(next))
		switch roll := rng.IntN(6); {
		case roll < 2:
			next[at] = []string{"x", "y", "a", "b"}[rng.IntN(4)]
		case roll < 3 && len(next) > 2:
			next = slices.Delete(next, at, at+1)
		case roll < 4:
			next = slices.Insert(next, at, []string{"x", "a", "b"}[rng.IntN(3)])
		default:
			block := next[at]
			next = slices.Delete(next, at, at+1)
			next = slices.Insert(next, rng.IntN(len(next)+1), block)
		}
	}
	return strings.Join(blocks, "\n\n") + "\n", strings.Join(next, "\n\n") + "\n"
}

func TestWithHeadroomTheShortenedSearchCompletesAndReadsTheWholeSearchesReadingsOnTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	compared, shortened := 0, 0
	check := func(name string, trees func() (live, next *Node)) {
		failure, done, shorter := shortcutsDiffer(trees, 4*alignBudget)
		if failure != "" {
			t.Errorf("%s: %s", name, failure)
		}
		if done {
			compared++
		}
		if shorter {
			shortened++
		}
	}
	samples := alignSamples()
	for seed := range uint64(20_000) {
		live, upload := shortcutRandomPair(seed)
		samples = append(samples, alignSample{fmt.Sprintf("random document %d", seed), live, upload})
	}
	for _, s := range samples {
		check(s.name, func() (live, next *Node) { return s.trees(t) })
	}
	for seed := range uint64(alignGenSeeds) {
		draw := alignGenDrawLive(t, seed, alignGenCaps)
		_, _, _, upload := draw.edit(t)
		for _, text := range []string{draw.markdown, upload} {
			check(fmt.Sprintf("seed %d", seed), func() (live, next *Node) {
				next, err := parseUnstamped(text, NewWriteBudget())
				if err != nil {
					t.Fatalf("seed %d: parse the upload: %v\n%s", seed, err, text)
				}
				return StripAnchorMarks(draw.live), next
			})
		}
	}
	t.Logf("compared %d uploads with the whole search; the shortcuts changed the work of %d", compared, shortened)
	if compared < 20_000 || shortened < 1_000 {
		t.Errorf("compared %d uploads and the shortcuts changed the work of %d, want at least 20000 and 1000", compared, shortened)
	}
}

func TestWithHeadroomTheShortenedSearchCompletesAndReadsTheWholeSearchesReadingsOnTheReadingsSearchShapes(t *testing.T) {
	t.Parallel()
	shapes := []alignSample{
		{
			"a unique line between two upload edits it could take",
			"x1\n\nx2\n\nu1\n\nOld\n\nu2\n", "u1\n\nNew\n\nu2\n\nx1\n\nx2\n\nOther\n",
		},
		{
			"repeated lines among unique ones, one dropped and two replaced",
			"a\n\nU0\n\na\n\nb\n\nU1\n\n- a\n- b\n\nb\n\nU2\n", "U0\n\nx\n\na\n\ny\n\nU1\n\n- a\n- b\n\nb\n\nU2\n",
		},
		{
			"a unique line replaced beside equal lists",
			"b\n\n- a\n- b\n\nU0\n\nU1\n\n- a\n- b\n\nb\n\nb\n", "b\n\na\n\nb\n\nU0\n\ny\n\n- a\n- b\n\n- a\n- b\n\nb\n",
		},
		{
			"a unique line replaced after another moved",
			"U0\n\n- a\n- b\n\n- a\n- b\n\nU1\n\na\n\nU2\n", "U0\n\ny\n\n- a\n- b\n\nU2\n\nU1\n\nx\n",
		},
		{
			"a repeated line replaced beside copies of another",
			"b\n\nU0\n\na\n\na\n\nb\n\nU1\n", "a\n\nU0\n\na\n\ny\n\nU1\n",
		},
		{
			"two copied quotes of equal lines, one kept with a line replaced",
			"> a\n>\n> a\n\n> a\n>\n> a\n\na\n", "> a\n>\n> b\n\nb\n",
		},
		{
			"the kept line moved past half the lines replaced",
			shortcutLines(8, shortcutText("a")), strings.TrimPrefix(shortcutLines(8, shortcutSplit(4, "b", "a")), "Kept.\n\n") + "Kept.\n",
		},
		{
			"the kept line written twice around half the lines replaced",
			shortcutLines(8, shortcutText("a")), shortcutLines(8, shortcutSplit(4, "b", "a")) + "Kept.\n",
		},
		{
			"lines replaced on each side of a unique line",
			"Kept.\n\na\n\na\n\na\n\nMid\n\na\n\na\n\na\n", "Kept.\n\nb\n\nb\n\nb\n\nMid\n\nb\n\nb\n\nb\n",
		},
		{
			"half the lines replaced on each side of a unique line",
			"Kept.\n\na\n\na\n\na\n\na\n\nMid\n\na\n\na\n\na\n\na\n", "Kept.\n\nb\n\nb\n\na\n\na\n\nMid\n\na\n\na\n\nb\n\nb\n",
		},
		{
			"equal list items, half replaced",
			"- a\n- a\n- a\n- a\n", "- b\n- b\n- a\n- a\n",
		},
		{
			"equal rows, each status changed",
			strings.Repeat("Row\n\nStatus: open\n\n", 4), strings.Repeat("Row\n\nStatus: done\n\n", 4),
		},
		{
			"rows, the first moved to the end",
			shortcutRows(6, shortcutText("Status: open")), strings.TrimPrefix(shortcutRows(6, shortcutText("Status: done")), "Row 0\n\nStatus: done\n\n") + "Row 0\n\nStatus: done\n",
		},
		{
			"rows, one status left open",
			shortcutRows(6, shortcutText("Status: open")), shortcutRows(6, shortcutSplit(1, "Status: open", "Status: done")),
		},
		{
			"rows, one with its status written twice",
			shortcutRows(6, shortcutText("Status: open")), strings.Replace(shortcutRows(6, shortcutText("Status: done")), "Row 1\n\n", "Row 1\n\nStatus: done\n\n", 1),
		},
	}
	for _, count := range []int{2, 3, 8, 32} {
		shapes = append(shapes, alignSample{fmt.Sprintf("%d equal lines, all replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutText("b"))})
	}
	for _, count := range []int{2, 4, 6, 9, 12} {
		shapes = append(shapes,
			alignSample{fmt.Sprintf("%d equal lines, the first half replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutSplit(count/2, "b", "a"))},
			alignSample{fmt.Sprintf("%d equal lines, the last half replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutSplit((count+1)/2, "a", "b"))},
			alignSample{fmt.Sprintf("%d equal lines, all but one replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutSplit(count-1, "b", "a"))},
		)
	}
	for _, count := range []int{2, 4, 8} {
		shapes = append(shapes, alignSample{fmt.Sprintf("%d rows, each status changed", count), shortcutRows(count, shortcutText("Status: open")), shortcutRows(count, shortcutText("Status: done"))})
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			failure, compared, _ := shortcutsDiffer(func() (live, next *Node) { return s.trees(t) }, 1<<40)
			if !compared {
				t.Fatal("the whole search did not complete, so the row compares nothing")
			}
			if failure != "" {
				t.Error(failure)
			}
		})
	}
}

func TestEveryRunLeavesTheSameShareAndStandInsAfterAPartRunsOutAmongThePoolsHosts(t *testing.T) {
	t.Parallel()
	s := alignSample{
		"a changed paragraph and quote, then a changed list",
		"Kept1\n\nOld root\n\n> Old inner\n>\n> Same\n\nKept2\n\n- P1\n- P2\n- P3\n- P4\n\nKept3\n",
		"Kept1\n\nNew root\n\n> New inner\n>\n> Same\n\nKept2\n\n- Q1\n- Q2\n- Q3\n- Q4\n\nKept3\n",
	}
	run := func(budget int) *alignedUpload {
		live, next := s.trees(t)
		return alignProbedForTest(live, next, writtenBlockIDs(next), budget, alignOptions{})
	}
	lifted := run(4 * alignBudget)
	if !alignedComplete(lifted) || len(lifted.parts) != 2 {
		t.Fatalf("the lifted alignment completed %t in %d parts, want it complete in two", alignedComplete(lifted), len(lifted.parts))
	}
	before, edited := 0, -1
	for _, phase := range lifted.parts[0].phases {
		if phase.name == readingPhaseEdited {
			edited = phase.spent
			break
		}
		before += phase.spent
	}
	if edited < 0 {
		t.Fatal("the first part runs no edited search, so no pool's hosts are walked")
	}
	from, to := lifted.preparationSpent+2*before, lifted.preparationSpent+2*(before+edited)+2
	for budget := from; budget <= to; budget++ {
		var seen string
		for range 16 {
			got := run(budget)
			shares := make([]int, len(got.parts))
			for at, part := range got.parts {
				shares[at] = part.share
			}
			reading := fmt.Sprintf("shares %v, stand-ins %v", shares, shortcutStands(got))
			if seen != "" && reading != seen {
				t.Fatalf("at a budget of %d units one run leaves %s and another %s", budget, seen, reading)
			}
			seen = reading
		}
	}
}

func shortcutStands(got *alignedUpload) map[string]string {
	livePaths, nextPaths := blockPaths(got.live), blockPaths(got.next)
	stands := map[string]string{}
	for held, pair := range got.pairs {
		if pair.standsIn {
			stands[livePaths[held]] = nextPaths[pair.next]
		}
	}
	return stands
}

func TestTheReadingsSearchShapesStandInWhereEveryReadingAgrees(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		alignSample
		stands map[string]string
	}{
		{
			alignSample{"each changed status stands in for its replacement between its unique rows",
				shortcutRows(3, shortcutText("Status: open")), shortcutRows(3, shortcutText("Status: done"))},
			map[string]string{"0": "0", "1": "1", "2": "2", "3": "3", "4": "4", "5": "5"},
		},
		{
			alignSample{"no replaced equal line stands in, since any of them reads as any replacement",
				shortcutLines(4, shortcutText("a")), shortcutLines(4, shortcutText("b"))},
			map[string]string{"0": "0"},
		},
		{
			alignSample{"neither of two equal lines stands in when one is kept and one replaced, since either can be the kept one",
				shortcutLines(2, shortcutText("a")), "Kept.\n\na\n\nb\n"},
			map[string]string{"0": "0"},
		},
		{
			alignSample{"a unique line between unique neighbours does not stand in where an edit past a neighbour reads as well",
				"x1\n\nx2\n\nu1\n\nOld\n\nu2\n", "u1\n\nNew\n\nu2\n\nx1\n\nx2\n\nOther\n"},
			map[string]string{"0": "3", "1": "4", "2": "0", "4": "2"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live, next := row.trees(t)
			got := alignProbedForTest(live, next, writtenBlockIDs(next), alignBudget, alignOptions{})
			if !alignedComplete(got) || len(got.unread) > 0 {
				t.Fatalf("the alignment completed %t and left %d blocks unread", alignedComplete(got), len(got.unread))
			}
			if stands := shortcutStands(got); !maps.Equal(stands, row.stands) {
				t.Errorf("the stand-ins are %v, want %v", stands, row.stands)
			}
		})
	}
}

func TestEachReadingsSearchShapeIsReadWhollyWithinTheCodesBudget(t *testing.T) {
	t.Parallel()
	same := func(blocks int) map[string]string {
		stands := map[string]string{}
		for at := range blocks {
			stands[fmt.Sprint(at)] = fmt.Sprint(at)
		}
		return stands
	}
	for _, row := range []struct {
		alignSample
		stands map[string]string
	}{
		{alignSample{"4,096 equal lines, all replaced", shortcutLines(4_096, shortcutText("a")), shortcutLines(4_096, shortcutText("b"))}, map[string]string{"0": "0"}},
		{alignSample{"4,096 equal lines, the first half replaced", shortcutLines(4_096, shortcutText("a")), shortcutLines(4_096, shortcutSplit(2_048, "b", "a"))}, map[string]string{"0": "0"}},
		{alignSample{"4,096 equal lines, the last half replaced", shortcutLines(4_096, shortcutText("a")), shortcutLines(4_096, shortcutSplit(2_048, "a", "b"))}, map[string]string{"0": "0"}},
		{alignSample{"32 rows, each status changed", shortcutRows(32, shortcutText("Status: open")), shortcutRows(32, shortcutText("Status: done"))}, same(64)},
		{alignSample{"256 rows, each status changed", shortcutRows(256, shortcutText("Status: open")), shortcutRows(256, shortcutText("Status: done"))}, same(512)},
		{alignSample{"2,048 rows, each status changed", shortcutRows(2_048, shortcutText("Status: open")), shortcutRows(2_048, shortcutText("Status: done"))}, same(4_096)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live, next := row.trees(t)
			walks := &readingWalks{}
			got := alignProbedForTest(live, next, writtenBlockIDs(next), alignBudget, alignOptions{walks: walks})
			if !alignedComplete(got) || len(got.unread) > 0 {
				t.Fatalf("the alignment completed %t and left %d blocks unread, having charged %d", alignedComplete(got), len(got.unread), got.charged)
			}
			if walks.visited == 0 || walks.overdrawn > 0 {
				t.Errorf("the walks visited %d blocks past their charge, of %d visited for %d charged", walks.overdrawn, walks.visited, walks.charged)
			}
			if stands := shortcutStands(got); !maps.Equal(stands, row.stands) {
				t.Errorf("%d blocks stand in, want %d", len(stands), len(row.stands))
			}
		})
	}
}
