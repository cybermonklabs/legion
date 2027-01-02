//go:build testhooks

package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func shortcutsDiffer(live, next *Node, budget int) (failure string, compared, shortened bool) {
	written := writtenBlockIDs(next)
	run := func(options alignOptions) *alignedUpload {
		return alignProbedForTest(live, next, written, budget, options)
	}
	whole := run(alignOptions{noShortcuts: true})
	if !alignedComplete(whole) {
		return "", false, false
	}
	walks := &readingWalks{}
	got := run(alignOptions{walks: walks, noCertainPairs: true})
	if !alignedComplete(got) {
		return fmt.Sprintf("with headroom of %d units the shortened search did not complete, where the whole search completed in %d", budget, whole.charged), true, false
	}
	if failure = walkFailure(walks, false); failure != "" {
		return failure, true, false
	}
	failure = alignedPairsDiffer(got, whole)
	if failure == "" {
		failure = alignedReadingsDiffer(got, whole)
	}
	if failure == "" {
		failure = certainPlacesDiffer(run(alignOptions{}), whole, written)
	}
	return failure, true, got.charged != whole.charged
}

func certainPlacesAgree(live, next *Node, written map[string]string) (failure string, judged bool) {
	whole := alignProbedForTest(live, next, written, 1<<40, alignOptions{noShortcuts: true})
	if !alignedComplete(whole) {
		return "", false
	}
	return certainPlacesDiffer(alignProbedForTest(live, next, written, alignBudget, alignOptions{}), whole, written), true
}

func certainPlacesAgreeOnTrees(live, next *Node) string {
	live = StripAnchorMarks(live)
	EnsureBlockIDs(live)
	failure, _ := certainPlacesAgree(live, next, writtenBlockIDs(next))
	return failure
}

func certainPlacesDiffer(engine, whole *alignedUpload, written map[string]string) string {
	keys := &oracleKeys{contents: map[string]int{}, types: map[string]int{}, same: newAlignRef(whole.live, whole.next, written).sameWrittenContent}
	var liveTypes, nextTypes []int
	liveTree, nextTree := readOracleTree(whole.live, keys, &liveTypes), readOracleTree(whole.next, keys, &nextTypes)
	forced, certain, containersCertain := oracleCertain(liveTree, nextTree)
	engineLive, engineNext := map[string]*Node{}, blockPaths(engine.next)
	for node, path := range blockPaths(engine.live) {
		engineLive[path] = node
	}
	for at, pair := range forced {
		livePath, place := liveTree.paths[pair[0]], nextTree.paths[pair[1]]
		if have := engine.pairs[engineLive[livePath]]; !have.standsIn || engineNext[have.next] != place {
			return fmt.Sprintf("live %s, forced by a certain container, does not stand in at its place %s", livePath, place)
		}
		if !certain[at] {
			continue
		}
		want := whole.pairs[liveTree.nodes[pair[0]]]
		switch {
		case want.standsIn && nextTree.paths[nextTree.index[want.next]] != place:
			return fmt.Sprintf("the whole search puts live %s, a certain place, at %s in every best reading, not at its place %s",
				livePath, nextTree.paths[nextTree.index[want.next]], place)
		case !want.standsIn && containersCertain:
			return fmt.Sprintf("the whole search refuses live %s, a certain place at %s, where every container of the shared start and end is certain", livePath, place)
		}
	}
	return ""
}

func shortcutCopies(count int, text func(int) string) []*Node {
	var blocks []*Node
	for at := range count {
		blocks = append(blocks, paragraph(text(at)))
	}
	return blocks
}

func shortcutLines(count int, text func(int) string) *Node {
	return synthDoc(append([]*Node{paragraph("Kept.")}, shortcutCopies(count, text)...)...)
}

func shortcutRows(count int, status func(int) string) *Node {
	rows := synthDoc()
	for row := range count {
		rows.Children = append(rows.Children, paragraph(fmt.Sprintf("Row %d", row)), paragraph(status(row)))
	}
	return rows
}

func shortcutThen(doc *Node, at int, texts ...string) *Node {
	doc.Children = slices.Insert(doc.Children, at, shortcutCopies(len(texts), func(index int) string { return texts[index] })...)
	return doc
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

func shortcutRandomPair(seed uint64) (live, upload *Node) {
	blocks, next := shortcutRandomTexts(seed)
	return shortcutDocument(blocks), shortcutDocument(next)
}

func shortcutRandomTexts(seed uint64) (blocks, next []string) {
	rng := rand.New(rand.NewPCG(seed, 11))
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
			blocks = append(blocks, shortcutList)
		}
	}
	next = slices.Clone(blocks)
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
	return blocks, next
}

const shortcutList = "- a\n- b"

func shortcutDocument(blocks []string) *Node {
	var drawn []*Node
	for _, text := range blocks {
		if text == shortcutList {
			drawn = append(drawn, bulletListAsRead(false, []*Node{paragraph("a")}, []*Node{paragraph("b")}))
			continue
		}
		drawn = append(drawn, paragraph(text))
	}
	return synthDoc(joinedAsRead(drawn)...)
}

func TestWithHeadroomTheShortenedSearchCompletesAndReadsTheWholeSearchesReadingsOnTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	var compared, shortened atomic.Int64
	check := func(t *testing.T, name string, live, next *Node) {
		t.Helper()
		failure, done, shorter := shortcutsDiffer(live, next, 4*alignBudget)
		if failure != "" {
			t.Errorf("%s: %s", name, failure)
		}
		if done {
			compared.Add(1)
		}
		if shorter {
			shortened.Add(1)
		}
	}
	samples := alignSamples(t)
	for seed := range uint64(20_000) {
		live, upload := shortcutRandomPair(seed)
		samples = append(samples, alignSample{fmt.Sprintf("random document %d", seed), live, upload})
	}
	const workers = 4
	var taken atomic.Int64
	t.Run("worker", func(t *testing.T) {
		for worker := range workers {
			t.Run(strconv.Itoa(worker), func(t *testing.T) {
				t.Parallel()
				for {
					at := int(taken.Add(1)) - 1
					if at < len(samples) {
						live, next := samples[at].trees()
						check(t, samples[at].name, live, next)
						continue
					}
					seed := uint64(at - len(samples))
					if seed >= alignGenSeeds {
						return
					}
					draw := alignGenDrawLive(t, seed, alignGenCaps)
					_, _, _, upload := draw.edit()
					for _, next := range []*Node{draw.written, upload} {
						check(t, fmt.Sprintf("seed %d", seed), StripAnchorMarks(draw.live), next)
					}
				}
			})
		}
	})
	t.Logf("compared %d uploads with the whole search; the shortcuts changed the work of %d", compared.Load(), shortened.Load())
	if compared.Load() < 20_000 || shortened.Load() < 1_000 {
		t.Errorf("compared %d uploads and the shortcuts changed the work of %d, want at least 20000 and 1000", compared.Load(), shortened.Load())
	}
}

func TestWithHeadroomTheShortenedSearchCompletesAndReadsTheWholeSearchesReadingsOnTheReadingsSearchShapes(t *testing.T) {
	t.Parallel()
	shapes := []alignSample{
		recordedSample(t,
			"a unique line between two upload edits it could take",
			"x1\n\nx2\n\nu1\n\nOld\n\nu2\n", "u1\n\nNew\n\nu2\n\nx1\n\nx2\n\nOther\n",
		),
		recordedSample(t,
			"repeated lines among unique ones, one dropped and two replaced",
			"a\n\nU0\n\na\n\nb\n\nU1\n\n- a\n- b\n\nb\n\nU2\n", "U0\n\nx\n\na\n\ny\n\nU1\n\n- a\n- b\n\nb\n\nU2\n",
		),
		recordedSample(t,
			"a unique line replaced beside equal lists",
			"b\n\n- a\n- b\n\nU0\n\nU1\n\n- a\n- b\n\nb\n\nb\n", "b\n\na\n\nb\n\nU0\n\ny\n\n- a\n- b\n\n- a\n- b\n\nb\n",
		),
		recordedSample(t,
			"a unique line replaced after another moved",
			"U0\n\n- a\n- b\n\n- a\n- b\n\nU1\n\na\n\nU2\n", "U0\n\ny\n\n- a\n- b\n\nU2\n\nU1\n\nx\n",
		),
		recordedSample(t,
			"a repeated line replaced beside copies of another",
			"b\n\nU0\n\na\n\na\n\nb\n\nU1\n", "a\n\nU0\n\na\n\ny\n\nU1\n",
		),
		recordedSample(t,
			"two copied quotes of equal lines, one kept with a line replaced",
			"> a\n>\n> a\n\n> a\n>\n> a\n\na\n", "> a\n>\n> b\n\nb\n",
		),
		{
			"the kept line moved past half the lines replaced",
			shortcutLines(8, shortcutText("a")), synthDoc(append(shortcutCopies(8, shortcutSplit(4, "b", "a")), paragraph("Kept."))...),
		},
		{
			"the kept line written twice around half the lines replaced",
			shortcutLines(8, shortcutText("a")), shortcutThen(shortcutLines(8, shortcutSplit(4, "b", "a")), 9, "Kept."),
		},
		recordedSample(t,
			"lines replaced on each side of a unique line",
			"Kept.\n\na\n\na\n\na\n\nMid\n\na\n\na\n\na\n", "Kept.\n\nb\n\nb\n\nb\n\nMid\n\nb\n\nb\n\nb\n",
		),
		recordedSample(t,
			"half the lines replaced on each side of a unique line",
			"Kept.\n\na\n\na\n\na\n\na\n\nMid\n\na\n\na\n\na\n\na\n", "Kept.\n\nb\n\nb\n\na\n\na\n\nMid\n\na\n\na\n\nb\n\nb\n",
		),
		recordedSample(t,
			"equal list items, half replaced",
			"- a\n- a\n- a\n- a\n", "- b\n- b\n- a\n- a\n",
		),
		recordedSample(t,
			"equal rows, each status changed",
			strings.Repeat("Row\n\nStatus: open\n\n", 4), strings.Repeat("Row\n\nStatus: done\n\n", 4),
		),
		{
			"rows, the first moved to the end",
			shortcutRows(6, shortcutText("Status: open")), shortcutThen(synthDoc(shortcutRows(6, shortcutText("Status: done")).Children[2:]...), 10, "Row 0", "Status: done"),
		},
		{
			"rows, one status left open",
			shortcutRows(6, shortcutText("Status: open")), shortcutRows(6, shortcutSplit(1, "Status: open", "Status: done")),
		},
		{
			"rows, one with its status written twice",
			shortcutRows(6, shortcutText("Status: open")), shortcutThen(shortcutRows(6, shortcutText("Status: done")), 3, "Status: done"),
		},
		recordedSample(t,
			"two equal paragraphs around a list at the start, the list's copy moved to the end and a longer list dropped",
			"Same.\n\n- a\n- b\n\nSame.\n\n- a\n- b\n- x\n\nOne.\n\nTwo.\n", "Same.\n\n- a\n- b\n\nSame.\n\nOne.\n\nTwo.\n\n- a\n- b\n",
		),
		recordedSample(t,
			"an unchanged named callout, then two equal paragraphs around a list, the list's copy moved to the end and a longer list dropped",
			standInCallout("c", "Kept.")+"\nSame.\n\n- a\n- b\n\nSame.\n\n- a\n- b\n- x\n\nOne.\n\nTwo.\n", standInCallout("c", "Kept.")+"\nSame.\n\n- a\n- b\n\nSame.\n\nOne.\n\nTwo.\n\n- a\n- b\n",
		),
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
	for _, count := range []int{2, 3, 5, 8} {
		for _, edit := range everydayEdits(count) {
			shapes = append(shapes, edit.alignSample)
		}
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			live, next := s.trees()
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

const everydayCopy = "To be decided."

type everydayEdit struct {
	alignSample
	place      func(path string) string
	keepsEvery bool
}

func everydayEdits(count int) []everydayEdit {
	join := func(blocks ...[]*Node) *Node { return synthDoc(slices.Concat(blocks...)...) }
	lines := func(texts ...string) []*Node { return shortcutThen(synthDoc(), 0, texts...).Children }
	copies := func() []*Node { return shortcutCopies(count, shortcutText(everydayCopy)) }
	headings := func(filled int) *Node {
		var blocks []*Node
		for index := range count {
			text := everydayCopy
			if index == filled {
				text = "We chose the second option."
			}
			blocks = append(blocks, heading(2, fmt.Sprintf("Part %d", index)), paragraph(text))
		}
		return synthDoc(blocks...)
	}
	items := func(texts ...string) *Node {
		list := bulletList(false)
		for _, text := range texts {
			list.Children = append(list.Children, listItem(false, paragraph(text)))
		}
		return list
	}
	listed := func() []*Node { return append(lines("Other text."), items(everydayCopy)) }
	itemCopies := slices.Repeat([]string{everydayCopy}, count)
	samePlace := func(path string) string { return path }
	return []everydayEdit{
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d copies, other text and a list holding one more copy, a paragraph inserted first", count),
				live: join(copies(), listed()), upload: join(lines("Inserted."), copies(), listed()),
			},
			place: everydayShift(0), keepsEvery: true,
		},
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d copies, the paragraphs before and after them edited", count),
				live: join(lines("First one."), copies(), lines("Last one.")), upload: join(lines("First one, edited."), copies(), lines("Last one, edited.")),
			},
			place: samePlace, keepsEvery: true,
		},
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d headings with a copy under each, one copy filled in", count),
				live: headings(-1), upload: headings(count / 2),
			},
			place: samePlace, keepsEvery: true,
		},
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d list items of copies, an item inserted first", count),
				live: synthDoc(items(itemCopies...)), upload: synthDoc(items(append([]string{"Inserted."}, itemCopies...)...)),
			},
			place: everydayShift(1),
		},
	}
}

func everydayShift(depth int) func(path string) string {
	return func(path string) string {
		parts := strings.Split(path, "/")
		if len(parts) > depth {
			at, _ := strconv.Atoi(parts[depth])
			parts[depth] = strconv.Itoa(at + 1)
		}
		return strings.Join(parts, "/")
	}
}

func TestAnEverydayEditOfTwoHundredCopiesLeavesEachUnchangedCopyStandingInOnlyAtItsOwnPlace(t *testing.T) {
	t.Parallel()
	for _, edit := range everydayEdits(200) {
		t.Run(edit.name, func(t *testing.T) {
			t.Parallel()
			EnsureBlockIDs(edit.live)
			_, _, live := writeLiveDocument(t, edit.live)
			aligned := matched(t, edit.upload, live, alignBudget)
			EnsureBlockIDs(edit.upload)
			uploaded := asUploadedCopy(edit.upload)
			stands, err := aligned.In(live, uploaded)
			if err != nil {
				t.Fatalf("the match's stand-ins in the uploaded copy: %v", err)
			}
			got := alignStandPaths(live, uploaded, stands)
			nextAt := map[string]*Node{}
			for node, path := range blockPaths(uploaded) {
				nextAt[path] = node
			}
			unchanged := 0
			for held, path := range blockPaths(live) {
				own := edit.place(path)
				stand, standing := got[path]
				if standing && stand != own {
					t.Errorf("live %s stands in at %s, want no place but its own %s", path, stand, own)
				}
				next := nextAt[own]
				if held.Type != "paragraph" || TextContent(held) != everydayCopy || next == nil || next.Type != "paragraph" || TextContent(next) != everydayCopy {
					continue
				}
				unchanged++
				if edit.keepsEvery && !standing {
					t.Errorf("the unchanged copy %s does not stand in at its own place %s", path, own)
				}
			}
			if unchanged < 199 {
				t.Fatalf("the edit leaves %d copies unchanged at their own places, want at least 199", unchanged)
			}
		})
	}
}

func TestEitherOrderOfThePooledRowsLeavesTheSameSharesAndStandInsWhereAPartRunsOutAmongThePoolsHosts(t *testing.T) {
	t.Parallel()
	s := recordedSample(t,
		"a changed paragraph and quote, then a changed list",
		"Kept1\n\nOld root\n\n> Old inner\n>\n> Same\n\nKept2\n\n- P1\n- P2\n- P3\n- P4\n\nKept3\n",
		"Kept1\n\nNew root\n\n> New inner\n>\n> Same\n\nKept2\n\n- Q1\n- Q2\n- Q3\n- Q4\n\nKept3\n",
	)
	type poolMet struct{ hosts, siblings []int }
	run := func(budget int, reversedPooled bool) (*alignedUpload, map[int]poolMet) {
		live, next := s.trees()
		met := map[int]poolMet{}
		edited := func(r *readings, part *readingPart) {
			if _, seen := met[part.id]; seen {
				return
			}
			var m poolMet
			for _, host := range r.searcher.pool.hosts {
				m.hosts = append(m.hosts, host)
				m.siblings = append(m.siblings, len(r.next.siblingsOf(host)))
			}
			met[part.id] = m
		}
		return alignProbedForTest(live, next, writtenBlockIDs(next), budget, alignOptions{reversedPooled: reversedPooled, edited: edited}), met
	}
	firstEdited := func(got *alignedUpload, met map[int]poolMet) (alignedPhase, poolMet, bool) {
		if len(got.parts) == 0 {
			return alignedPhase{}, poolMet{}, false
		}
		at := slices.IndexFunc(got.parts[0].phases, func(phase alignedPhase) bool { return phase.name == readingPhaseEdited })
		if at < 0 {
			return alignedPhase{}, poolMet{}, false
		}
		return got.parts[0].phases[at], met[got.parts[0].id], true
	}
	outcome := func(got *alignedUpload) string {
		shares := make([]int, len(got.parts))
		for at, part := range got.parts {
			shares[at] = part.share
		}
		return fmt.Sprintf("shares %v, stand-ins %v", shares, shortcutStands(got))
	}
	lifted, _ := run(4*alignBudget, false)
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
	incomplete, bothOrders, eitherAlone := 0, 0, 0
	for budget := from; budget <= to; budget++ {
		forward, forwardMet := run(budget, false)
		backward, backwardMet := run(budget, true)
		if first, last := outcome(forward), outcome(backward); first != last {
			t.Fatalf("at a budget of %d units the pool's rows met first to last leave %s, and met last to first %s", budget, first, last)
		}
		phase, met, ran := firstEdited(forward, forwardMet)
		if !ran || phase.complete {
			continue
		}
		incomplete++
		if len(met.hosts) != 2 {
			continue
		}
		_, other, _ := firstEdited(backward, backwardMet)
		reversed := slices.Clone(met.hosts)
		slices.Reverse(reversed)
		if !slices.Equal(other.hosts, reversed) {
			t.Fatalf("at a budget of %d units the pool met its hosts as %v with its rows first to last and as %v with them last to first, want the second the first reversed",
				budget, met.hosts, other.hosts)
		}
		bothOrders++
		if remainder := phase.share - phase.spent; remainder >= slices.Max(met.siblings) && remainder < met.siblings[0]+met.siblings[1] {
			eitherAlone++
		}
	}
	if incomplete == 0 {
		t.Errorf("no budget from %d to %d units leaves the first part's edited search incomplete, so none runs out among the pool's hosts", from, to)
	}
	if bothOrders == 0 {
		t.Errorf("no budget from %d to %d units runs the first part's edited search out after its pool met two hosts, so the hosts' order was never tried", from, to)
	}
	if eitherAlone == 0 {
		t.Errorf("no budget from %d to %d units runs the first part's edited search out with a remainder that holds either host's siblings alone but not both", from, to)
	}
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
				shortcutLines(2, shortcutText("a")), recordedWithoutIDs(t, "Kept.\n\na\n\nb\n")},
			map[string]string{"0": "0"},
		},
		{
			recordedSample(t, "a unique line between unique neighbours does not stand in where an edit past a neighbour reads as well",
				"x1\n\nx2\n\nu1\n\nOld\n\nu2\n", "u1\n\nNew\n\nu2\n\nx1\n\nx2\n\nOther\n"),
			map[string]string{"0": "3", "1": "4", "2": "0", "4": "2"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live, next := row.trees()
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
			live, next := row.trees()
			walks := &readingWalks{}
			got := alignProbedForTest(live, next, writtenBlockIDs(next), alignBudget, alignOptions{walks: walks})
			if !alignedComplete(got) || len(got.unread) > 0 {
				t.Fatalf("the alignment completed %t and left %d blocks unread, having charged %d", alignedComplete(got), len(got.unread), got.charged)
			}
			if failure := walkFailure(walks, true); failure != "" {
				t.Error(failure)
			}
			if stands := shortcutStands(got); !maps.Equal(stands, row.stands) {
				t.Errorf("%d blocks stand in, want %d", len(stands), len(row.stands))
			}
		})
	}
}
