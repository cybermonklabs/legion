package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
)

// exchangeOrder is the order the exchange sort that orderByRank keeps leaves ranks in, as the
// positions of the marks it started from: for each position in turn, every later rank lower than
// the one standing there swaps into it.
func exchangeOrder(ranks []int) []int {
	ranks = slices.Clone(ranks)
	order := make([]int, len(ranks))
	for position := range order {
		order[position] = position
	}
	for i := range ranks {
		for j := i + 1; j < len(ranks); j++ {
			if ranks[j] < ranks[i] {
				ranks[i], ranks[j] = ranks[j], ranks[i]
				order[i], order[j] = order[j], order[i]
			}
		}
	}
	return order
}

// identifiedMarks is a mark of each type, each told from the others by a link's href naming its
// position, which no reordering reads: only a mark's type gives its rank.
func identifiedMarks(types []string) []Mark {
	marks := make([]Mark, len(types))
	for position, markType := range types {
		marks[position] = Mark{Type: markType, Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(strconv.Itoa(position))}}}
	}
	return marks
}

// positionsOf is the position each mark of marks came from (identifiedMarks).
func positionsOf(t *testing.T, marks []Mark) []int {
	t.Helper()
	positions := make([]int, len(marks))
	for index, mark := range marks {
		position, err := strconv.Atoi(mark.Attrs.Core.(LinkAttrs).Href.Value())
		if err != nil {
			t.Fatal(err)
		}
		positions[index] = position
	}
	return positions
}

// A text's marks keep the writing order the exchange sort gives them at every length, ties
// included, although that sort is not stable: the reordering of a list too long for the sort
// itself (rankExchanges) leaves each generated list, and each list of marks a text of the corpus
// holds, in the exchange sort's order. Lists of one kind, of every kind and of links that differ
// only in their attributes are generated at every length below 300, and lists cycling one, three or
// six kinds at 17, 1,000 and 58,254 marks, as many as a 1 MiB request names. Some of them reorder
// ties, so a stable sort by rank fails here.
func TestEveryMarkListKeepsTheExchangeSortsOrder(t *testing.T) {
	t.Parallel()
	kinds := []string{"link", "strong", "emphasis", "strike_through", "inlineCode", "anchor"}
	tiesReordered := 0
	check := func(name string, types []string) {
		t.Helper()
		ranks := make([]int, len(types))
		for position, markType := range types {
			ranks[position] = renderMarkRank(markType)
		}
		want := exchangeOrder(ranks)
		marks := identifiedMarks(types)
		rankExchanges(marks)
		if got := positionsOf(t, marks); !slices.Equal(got, want) {
			t.Fatalf("%s: rankExchanges ordered the marks from positions %v, the exchange sort from %v", name, got, want)
		}
		marks = identifiedMarks(types)
		orderByRank(marks)
		if got := positionsOf(t, marks); !slices.Equal(got, want) {
			t.Fatalf("%s: orderByRank ordered the marks from positions %v, the exchange sort from %v", name, got, want)
		}
		stable := make([]int, len(ranks))
		for position := range stable {
			stable[position] = position
		}
		slices.SortStableFunc(stable, func(left, right int) int { return ranks[left] - ranks[right] })
		if !slices.Equal(stable, want) {
			tiesReordered++
		}
	}

	random := rand.New(rand.NewPCG(3829, 2406))
	for length := range 300 {
		for _, pool := range [][]string{kinds, {"strong"}, {"link"}, {"emphasis", "link"}, {"strong", "emphasis", "strike_through"}} {
			types := make([]string, length)
			for position := range types {
				types[position] = pool[random.IntN(len(pool))]
			}
			check("generated "+strconv.Itoa(length), types)
		}
	}
	atRequestLimit := (1 << 20) / len(`{"type":"strong"},`)
	for _, pool := range [][]string{{"strong"}, {"strong", "emphasis", "strike_through"}, kinds} {
		for _, length := range []int{exchangeOrderedMarks + 1, 1_000, atRequestLimit} {
			types := make([]string, length)
			for position := range types {
				types[position] = pool[position%len(pool)]
			}
			check("cycling "+strconv.Itoa(len(pool))+" kinds, "+strconv.Itoa(length)+" marks", types)
		}
	}

	for _, document := range corpusMarkdown(t) {
		doc, err := Parse(document.markdown)
		if err != nil {
			t.Fatalf("%s: %v", document.name, err)
		}
		Walk(doc, func(node *Node) bool {
			marks, _ := renderedMarks(node.Marks)
			marks = slices.Clone(marks)
			sortMarks(marks)
			types := make([]string, len(marks))
			for position, mark := range marks {
				types[position] = mark.Type
			}
			check(document.name, types)
			return true
		})
	}
	if tiesReordered == 0 {
		t.Fatal("no list reorders a tie, so a stable sort would pass")
	}
}

// tieMarks is a mark of each type, told from the others by a carried attribute naming its position
// in six digits, which sortMarks reads after the type: so sortMarks leaves the marks of each type in
// their positions' order, and only the ordering by rank can reorder them.
func tieMarks(types []string) []Mark {
	marks := make([]Mark, len(types))
	for position, markType := range types {
		marks[position] = Mark{Type: markType, Attrs: MarkAttrs{carried: carriedAttrs{"tie": fmt.Sprintf("%06d", position)}}}
	}
	return marks
}

// tiePositions is the position each mark of marks came from (tieMarks).
func tiePositions(t *testing.T, marks []Mark) []int {
	t.Helper()
	positions := make([]int, len(marks))
	for index, mark := range marks {
		position, err := strconv.Atoi(mark.Attrs.carried["tie"].(string))
		if err != nil {
			t.Fatal(err)
		}
		positions[index] = position
	}
	return positions
}

// visibleMarks sorts a text's marks by type name (sortMarks) before it orders them by rank, so a
// list of one kind, or of kinds whose names already sort by rank, reorders no tie, and a stable sort
// in place of orderByRank gives main's order there. Marks cycling strong, emphasis and
// strike_through reorder ties, and 17 of them are the fewest that rankExchanges orders.
func TestVisibleMarksKeepsMainsOrderOfMarksCyclingThreeKinds(t *testing.T) {
	t.Parallel()
	cycle := []string{"strong", "emphasis", "strike_through"}
	types := make([]string, exchangeOrderedMarks+1)
	for position := range types {
		types[position] = cycle[position%len(cycle)]
	}
	// main's visibleMarks: the exchange sort over sortMarks' order.
	mains := tieMarks(types)
	sortMarks(mains)
	for i := range mains {
		for j := i + 1; j < len(mains); j++ {
			if renderMarkRank(mains[j].Type) < renderMarkRank(mains[i].Type) {
				mains[i], mains[j] = mains[j], mains[i]
			}
		}
	}
	want := tiePositions(t, mains)
	if got := tiePositions(t, visibleMarks(tieMarks(types))); !slices.Equal(got, want) {
		t.Fatalf("visibleMarks ordered the marks from positions %v, main from %v", got, want)
	}
	stable := tieMarks(types)
	sortMarks(stable)
	slices.SortStableFunc(stable, func(left, right Mark) int {
		return renderMarkRank(left.Type) - renderMarkRank(right.Type)
	})
	if slices.Equal(tiePositions(t, stable), want) {
		t.Fatal("main's order of these marks is a stable sort's, so the case reorders no tie")
	}
}

// TestRenderWritesATextUnderManyMarksInNLogNWork guards against ordering a text's marks for writing
// in work that grows faster than n log n in its marks, as the exchange sort that orderByRank keeps
// for short lists does: over the marks of one long text it grows with their square.
func TestRenderWritesATextUnderManyMarksInNLogNWork(t *testing.T) {
	runLinearRow(t)
}

// manyMarksShapes renders a live-editor text under marks whose type names sort in another order than
// their ranks, so the ordering must move them: emphasis and strong, and strong, emphasis and
// strike_through.
func manyMarksShapes() []countedShape {
	return withLinearReadings([]countedShape{
		manyMarksShape("a text under marks alternating emphasis and strong", "emphasis", "strong"),
		manyMarksShape("a text under marks cycling strong, emphasis and strike_through", "strong", "emphasis", "strike_through"),
	}, manyMarksReadings)
}

// manyMarksShape is one text, "a", under size marks whose types cycle through types: the tree
// ReadForRendering reads from a live-editor text whose marks are each its own attribute key, as the
// editor writes a record mark (`<type>--` and eight characters, which yattrToMarkName reads), with
// its marks sorted as the reader leaves them. The tree is built here rather than read, because the
// reader takes a text's keys in Go's map order, and a counted preparation must do the same work in
// both children. The operation is the server's render; a body character is a character of a key.
func manyMarksShape(shape string, types ...string) countedShape {
	leaf := linearShape(shape, "RenderWithLayout", "mark")
	leaf.nLogNGrowth = true
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		marks := make([]Mark, size)
		characters := 0
		for i := range marks {
			marks[i] = Mark{Type: types[i%len(types)]}
			characters += len(fmt.Sprintf("%s--%08x", marks[i].Type, i))
		}
		sortMarks(marks)
		doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "a", Marks: marks}}}}}
		return size, characters, func() countedResult {
			markdown, _, _, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatalf("RenderWithLayout of the text under %d marks: %v", size, err)
			}
			return countedResult{text: markdown, rendered: true}
		}
	}
	return leaf
}

// Many-marks readings (Go 1.27.3).
var manyMarksReadings = map[string]linearReading{
	"a text under marks alternating emphasis and strong/RenderWithLayout":             {2048, countedReading{past: 700.3799525669643, most: 693.5208740234375, pastMost: 2801.5198102678572, bytesPastMost: 3050.825892857143, targetC: 8.5, bytesTargetC: 8.5}},
	"a text under marks cycling strong, emphasis and strike_through/RenderWithLayout": {2048, countedReading{past: 933.8142438616071, most: 919.9650268554688, pastMost: 3735.2569754464284, bytesPastMost: 3251.6071428571428, targetC: 9.66552734375, bytesTargetC: 9.66552734375}},
}
