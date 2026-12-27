package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func alignShortenedForTest(live, next *Node, written map[string]string, budget int, noShortcuts bool) (*alignedUpload, bool) {
	a := newAligner(live, next, written, budget)
	r := a.newReadings(live, next)
	r.noShortcuts = noShortcuts
	complete := true
	r.trace = func(_ *readings, event readingEvent) {
		switch event.kind {
		case readingEventPreparation:
			complete = complete && event.complete
		case readingEventPart:
			complete = complete && event.strict != nil && !event.degraded
		}
	}
	r.force()
	r.decide()
	r.apply()
	return &alignedUpload{live: live, next: next, pairs: a.pairs, unread: a.unread, charged: budget - a.left}, complete
}

func shortenedPairsDiffer(got, whole *alignedUpload) string {
	nextPaths := blockPaths(whole.next)
	name := func(node *Node) string {
		if node == nil {
			return "none"
		}
		return nextPaths[node]
	}
	for held, path := range blockPaths(whole.live) {
		want, wanted := whole.pairs[held]
		have, had := got.pairs[held]
		if wanted != had || want.next != have.next || want.carry != have.carry || want.standsIn != have.standsIn {
			return fmt.Sprintf("live %s pairs with %s (paired %t, stands in %t, carries to %s), where the whole search pairs it with %s (paired %t, stands in %t, carries to %s)",
				path, name(have.next), had, have.standsIn, name(have.carry), name(want.next), wanted, want.standsIn, name(want.carry))
		}
		if got.unread[held] != whole.unread[held] {
			return fmt.Sprintf("live %s is unread %t, where the whole search leaves it unread %t", path, got.unread[held], whole.unread[held])
		}
	}
	return ""
}

func shortcutsDiffer(live, next *Node, budget int) (failure string, compared, shortened bool) {
	written := writtenBlockIDs(next)
	whole, complete := alignShortenedForTest(live, next, written, budget, true)
	if !complete {
		return "", false, false
	}
	got, complete := alignShortenedForTest(live, next, written, budget, false)
	if !complete {
		return fmt.Sprintf("the search with its shortcuts did not complete within %d units, where the whole search completed in %d", budget, whole.charged), true, false
	}
	return shortenedPairsDiffer(got, whole), true, got.charged != whole.charged
}

func shortcutTrees(t *testing.T, liveText, uploadText string) (live, next *Node) {
	t.Helper()
	live, err := Parse(liveText)
	if err != nil {
		t.Fatalf("parse the live document: %v", err)
	}
	EnsureBlockIDs(live)
	next, err = parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse the upload: %v", err)
	}
	return StripAnchorMarks(live), next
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

func TestTheShortenedSearchReadsTheWholeSearchesPairsOnTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	compared, shortened := 0, 0
	check := func(name string, live, next *Node) {
		failure, done, shorter := shortcutsDiffer(live, next, 4*alignBudget)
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
	type sample struct{ name, live, upload string }
	var samples []sample
	for _, group := range alignRowGroups() {
		for _, row := range group.rows {
			samples = append(samples, sample{"ids/" + group.name + "/" + row.name, row.live, row.upload})
		}
	}
	for _, row := range alignStandRows() {
		samples = append(samples, sample{"alignment stand-ins/" + row.name, row.live, row.upload})
	}
	for _, row := range standInRows {
		if !row.noBlocks {
			samples = append(samples, sample{"decided stand-ins/" + row.name, row.live, row.upload})
		}
	}
	for seed := range uint64(192) {
		if live, upload, shaped := oracleDrawnPair(rand.New(rand.NewPCG(seed, 7439))); shaped {
			samples = append(samples, sample{fmt.Sprintf("oracle draw %d", seed), live, upload})
		}
	}
	for seed := range uint64(20_000) {
		live, upload := shortcutRandomPair(seed)
		samples = append(samples, sample{fmt.Sprintf("random document %d", seed), live, upload})
	}
	for _, s := range samples {
		if strings.Contains(s.upload, "<<id ") {
			continue
		}
		live, next := shortcutTrees(t, s.live, s.upload)
		check(s.name, live, next)
	}
	for seed := range uint64(alignGenSeeds) {
		draw := alignGenDrawLive(t, seed, alignGenCaps)
		live := StripAnchorMarks(draw.live)
		_, _, _, upload := draw.edit(t)
		for _, text := range []string{draw.markdown, upload} {
			next, err := parseUnstamped(text, NewWriteBudget())
			if err != nil {
				t.Fatalf("seed %d: parse the upload: %v\n%s", seed, err, text)
			}
			check(fmt.Sprintf("seed %d", seed), live, next)
		}
	}
	t.Logf("compared %d uploads with the whole search; the shortcuts changed the work of %d", compared, shortened)
	if compared < 20_000 || shortened < 1_000 {
		t.Errorf("compared %d uploads and the shortcuts changed the work of %d, want at least 20000 and 1000", compared, shortened)
	}
}

func TestTheShortenedSearchReadsTheWholeSearchesPairsOnTheReadingsSearchShapes(t *testing.T) {
	t.Parallel()
	type shape struct{ name, live, upload string }
	shapes := []shape{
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
		shapes = append(shapes, shape{fmt.Sprintf("%d equal lines, all replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutText("b"))})
	}
	for _, count := range []int{2, 4, 6, 9, 12} {
		shapes = append(shapes,
			shape{fmt.Sprintf("%d equal lines, the first half replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutSplit(count/2, "b", "a"))},
			shape{fmt.Sprintf("%d equal lines, the last half replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutSplit((count+1)/2, "a", "b"))},
			shape{fmt.Sprintf("%d equal lines, all but one replaced", count), shortcutLines(count, shortcutText("a")), shortcutLines(count, shortcutSplit(count-1, "b", "a"))},
		)
	}
	for _, count := range []int{2, 4, 8} {
		shapes = append(shapes, shape{fmt.Sprintf("%d rows, each status changed", count), shortcutRows(count, shortcutText("Status: open")), shortcutRows(count, shortcutText("Status: done"))})
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			live, next := shortcutTrees(t, s.live, s.upload)
			failure, compared, _ := shortcutsDiffer(live, next, 1<<40)
			if !compared {
				t.Fatal("the whole search did not complete, so the row compares nothing")
			}
			if failure != "" {
				t.Error(failure)
			}
		})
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
		name, live, upload string
		stands             map[string]string
	}{
		{
			name: "each changed status stands in for its replacement between its unique rows",
			live: shortcutRows(3, shortcutText("Status: open")), upload: shortcutRows(3, shortcutText("Status: done")),
			stands: map[string]string{"0": "0", "1": "1", "2": "2", "3": "3", "4": "4", "5": "5"},
		},
		{
			name: "no replaced equal line stands in, since any of them reads as any replacement",
			live: shortcutLines(4, shortcutText("a")), upload: shortcutLines(4, shortcutText("b")),
			stands: map[string]string{"0": "0"},
		},
		{
			name: "neither of two equal lines stands in when one is kept and one replaced, since either can be the kept one",
			live: shortcutLines(2, shortcutText("a")), upload: "Kept.\n\na\n\nb\n",
			stands: map[string]string{"0": "0"},
		},
		{
			name: "a unique line between unique neighbours does not stand in where an edit past a neighbour reads as well",
			live: "x1\n\nx2\n\nu1\n\nOld\n\nu2\n", upload: "u1\n\nNew\n\nu2\n\nx1\n\nx2\n\nOther\n",
			stands: map[string]string{"0": "3", "1": "4", "2": "0", "4": "2"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live, next := shortcutTrees(t, row.live, row.upload)
			got, complete := alignShortenedForTest(live, next, writtenBlockIDs(next), alignBudget, false)
			if !complete || len(got.unread) > 0 {
				t.Fatalf("the alignment completed %t and left %d blocks unread", complete, len(got.unread))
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
		name, live, upload string
		stands             map[string]string
	}{
		{"4,096 equal lines, all replaced", shortcutLines(4_096, shortcutText("a")), shortcutLines(4_096, shortcutText("b")), map[string]string{"0": "0"}},
		{"4,096 equal lines, the first half replaced", shortcutLines(4_096, shortcutText("a")), shortcutLines(4_096, shortcutSplit(2_048, "b", "a")), map[string]string{"0": "0"}},
		{"4,096 equal lines, the last half replaced", shortcutLines(4_096, shortcutText("a")), shortcutLines(4_096, shortcutSplit(2_048, "a", "b")), map[string]string{"0": "0"}},
		{"32 rows, each status changed", shortcutRows(32, shortcutText("Status: open")), shortcutRows(32, shortcutText("Status: done")), same(64)},
		{"256 rows, each status changed", shortcutRows(256, shortcutText("Status: open")), shortcutRows(256, shortcutText("Status: done")), same(512)},
		{"2,048 rows, each status changed", shortcutRows(2_048, shortcutText("Status: open")), shortcutRows(2_048, shortcutText("Status: done")), same(4_096)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live, next := shortcutTrees(t, row.live, row.upload)
			got, complete := alignShortenedForTest(live, next, writtenBlockIDs(next), alignBudget, false)
			if !complete || len(got.unread) > 0 {
				t.Fatalf("the alignment completed %t and left %d blocks unread, having charged %d", complete, len(got.unread), got.charged)
			}
			if stands := shortcutStands(got); !maps.Equal(stands, row.stands) {
				t.Errorf("%d blocks stand in, want %d", len(stands), len(row.stands))
			}
		})
	}
}
