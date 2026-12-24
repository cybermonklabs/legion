package pmdoc

import (
	"cmp"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

// tieMarks is a mark of each type, told from the others by a carried attribute naming its position
// in six digits, which sortMarks reads after the type and no ordering by rank reads: so sortMarks
// leaves the marks of each type in their positions' order, and only the ordering by rank can
// reorder them.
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

// exchangeSortOrder is marks in the order the exchange sort by rank leaves them: for each position
// in turn, every later mark of a lower rank than the one standing there swaps into it.
func exchangeSortOrder(marks []Mark) []Mark {
	marks = slices.Clone(marks)
	for i := range marks {
		for j := i + 1; j < len(marks); j++ {
			if renderMarkRank(marks[j].Type) < renderMarkRank(marks[i].Type) {
				marks[i], marks[j] = marks[j], marks[i]
			}
		}
	}
	return marks
}

func byRank(left, right Mark) int {
	return cmp.Compare(renderMarkRank(left.Type), renderMarkRank(right.Type))
}

// A text's marks keep the writing order the exchange sort gives them at every length, ties
// included, although that sort is not stable: the reordering of a list too long for the sort
// itself (rankExchanges) leaves each generated list, and each list of marks a text of the corpus
// holds, in the exchange sort's order. Lists of one kind, of every kind and of links are generated
// at every length below 300, and lists cycling one, three or six kinds at 17 and 1,000 marks. Some
// of them reorder ties, so a stable sort by rank fails here.
func TestEveryMarkListKeepsTheExchangeSortsOrder(t *testing.T) {
	t.Parallel()
	kinds := []string{"link", "strong", "emphasis", "strike_through", "inlineCode", "anchor"}
	tiesReordered := 0
	check := func(name string, types []string) {
		t.Helper()
		want := tiePositions(t, exchangeSortOrder(tieMarks(types)))
		marks := tieMarks(types)
		rankExchanges(marks)
		if got := tiePositions(t, marks); !slices.Equal(got, want) {
			t.Fatalf("%s: rankExchanges ordered the marks from positions %v, the exchange sort from %v", name, got, want)
		}
		marks = tieMarks(types)
		orderByRank(marks)
		if got := tiePositions(t, marks); !slices.Equal(got, want) {
			t.Fatalf("%s: orderByRank ordered the marks from positions %v, the exchange sort from %v", name, got, want)
		}
		stable := tieMarks(types)
		slices.SortStableFunc(stable, byRank)
		if !slices.Equal(tiePositions(t, stable), want) {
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
	for _, pool := range [][]string{{"strong"}, {"strong", "emphasis", "strike_through"}, kinds} {
		for _, length := range []int{exchangeOrderedMarks + 1, 1_000} {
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

// visibleMarks sorts a text's marks by type name (sortMarks) before it orders them by rank, so a
// list of one kind, or of kinds whose names already sort by rank, reorders no tie, and a stable sort
// in place of orderByRank gives the exchange sort's order there. Marks cycling strong, emphasis and
// strike_through reorder ties, and 17 of them are the fewest that rankExchanges orders.
func TestVisibleMarksKeepsTheExchangeSortsOrderOfMarksCyclingThreeKinds(t *testing.T) {
	t.Parallel()
	cycle := []string{"strong", "emphasis", "strike_through"}
	types := make([]string, exchangeOrderedMarks+1)
	for position := range types {
		types[position] = cycle[position%len(cycle)]
	}
	sorted := tieMarks(types)
	sortMarks(sorted)
	want := tiePositions(t, exchangeSortOrder(sorted))
	if got := tiePositions(t, visibleMarks(tieMarks(types))); !slices.Equal(got, want) {
		t.Fatalf("visibleMarks ordered the marks from positions %v, the exchange sort from %v", got, want)
	}
	slices.SortStableFunc(sorted, byRank)
	if slices.Equal(tiePositions(t, sorted), want) {
		t.Fatal("the exchange sort's order of these marks is a stable sort's, so the case reorders no tie")
	}
}

// scanOrderMarks is orderMarks with helpers that scan a neighbour's marks for each mark
// (containsSameMark), the order the lookups must keep.
func scanOrderMarks(active, next []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling) ([]Mark, []Mark) {
	spelled := spelledAs{wwwBare: wwwBare, bareEmails: spelling.bareEmails}
	var following []Mark
	if index+1 < len(nodes) {
		following = spelledMarks(nodes[index+1], escapePipes, spelled)
	}
	keepingOpen := func(active, marks, following []Mark) []Mark {
		kept := scanSharedOpenMarks(active, marks)
		ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
		for _, carried := range []bool{true, false} {
			for _, mark := range marks {
				if !containsSameMark(active[:kept], mark) && containsSameMark(following, mark) == carried {
					ordered = append(ordered, mark)
				}
			}
		}
		return codeInnermost(ordered)
	}
	byReach := func(active, marks []Mark, index int) []Mark {
		kept := scanSharedOpenMarks(active, marks)
		ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
		type reach struct {
			mark  Mark
			texts int
		}
		rest := make([]reach, 0, len(marks))
		for _, mark := range marks {
			if !containsSameMark(active[:kept], mark) {
				rest = append(rest, reach{mark: mark, texts: 1})
			}
		}
		for texts, reaching := 1, len(rest); reaching > 0 && index+texts < len(nodes); texts++ {
			later := spelledMarks(nodes[index+texts], escapePipes, spelled)
			reaching = 0
			for at := range rest {
				if rest[at].texts == texts && containsSameMark(later, rest[at].mark) {
					rest[at].texts++
					reaching++
				}
			}
		}
		slices.SortStableFunc(rest, func(a, b reach) int { return cmp.Compare(b.texts, a.texts) })
		for _, carried := range rest {
			ordered = append(ordered, carried.mark)
		}
		return codeInnermost(ordered)
	}
	reopening := func(active, marks []Mark) []Mark {
		ordered := make([]Mark, 0, len(marks))
		for _, held := range []bool{false, true} {
			for _, mark := range marks {
				if containsSameMark(active, mark) == held {
					ordered = append(ordered, mark)
				}
			}
		}
		return codeInnermost(ordered)
	}
	switch spelling.order {
	case marksKeptOpen:
		next = keepingOpen(active, next, following)
		if index+1 < len(nodes) {
			var after []Mark
			if index+2 < len(nodes) {
				after = spelledMarks(nodes[index+2], escapePipes, spelled)
			}
			following = keepingOpen(next, following, after)
		}
	case marksByReach:
		next = byReach(active, next, index)
		if index+1 < len(nodes) {
			following = byReach(next, following, index+1)
		}
	case marksReopened:
		next = reopening(active, next)
		following = reopening(next, following)
	}
	return next, following
}

func scanSharedOpenMarks(active, marks []Mark) int {
	kept := 0
	for kept < len(active) && containsSameMark(marks, active[kept]) {
		kept++
	}
	return kept
}

func scanClosesOrOpensDelimiterBeside(beside, text *Node) bool {
	if beside.Type != "text" || !hasDelimiterMark(beside.Marks) {
		return false
	}
	for _, mark := range text.Marks {
		if (markDelimiter(mark) != 0 || mark.Type == "inlineCode") && !containsSameMark(beside.Marks, mark) {
			return false
		}
	}
	return true
}

// neighbourMarks is marks that sameMark tells apart in each way it can: by type, by a record
// mark's id, by a link's address and title, by a marker that is held or not, and by an
// unrecognized value; and marks it finds equal although their values differ, a mark with no typed
// fields beside one whose typed fields are all unset.
var neighbourMarks = []Mark{
	{Type: "strong"},
	{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{}}},
	{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("_")}}},
	{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("")}}},
	{Type: "emphasis"},
	{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}},
	{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": "1"}}},
	{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": int64(1)}}},
	{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": 1.0, "y": nil}}},
	{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": map[string]any{"n": int64(1)}}}},
	{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": map[string]any{"n": 1.0}}}},
	{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": "1", "y": "2"}}},
	{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": "1", "y": "3"}}},
	{Type: "strike_through"},
	{Type: "inlineCode"},
	{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://a.example")}}},
	{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://b.example")}}},
	{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://a.example"), Title: Some("t")}}},
	{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}}},
}

// Runs of two and three neighbouring texts that share marks are ordered as scanOrderMarks orders
// them, in each order that reads a neighbour's marks (marksKeptOpen, marksByReach,
// marksReopened), and are found to close or open a delimiter beside each other as a scan finds
// them: the lookups that read a neighbour's marks (markLookup) answer as a scan of them does.
// Among the runs are texts under fewer marks than a lookup scans and under more, which it files
// by key; a text after one that shares fewer than all of its open marks from the outermost, where
// keepingOpen and byReach keep open only those it shares; and marks that the next two texts both
// carry, which byReach ranks equally far.
func TestOrderMarksMatchesAScanForNeighbouringTexts(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(3417, 3829))
	pick := func(count int) []Mark {
		marks := make([]Mark, count)
		for i := range marks {
			marks[i] = neighbourMarks[random.IntN(len(neighbourMarks))]
		}
		return marks
	}
	filed, sharedFewer, equallyFar := 0, 0, 0
	for trial := range 1000 {
		count := random.IntN(3 * scannedMarks)
		if trial%10 == 0 {
			count = 100 + random.IntN(100)
		}
		shared := pick(count)
		nodes := make([]*Node, 2+random.IntN(2))
		for i := range nodes {
			marks := make([]Mark, 0, len(shared)+4)
			for _, mark := range shared {
				if random.IntN(8) != 0 {
					marks = append(marks, mark)
				}
			}
			marks = append(marks, pick(random.IntN(4))...)
			sortMarks(marks)
			nodes[i] = &Node{Type: "text", Text: string(rune('a' + i)), Marks: marks}
			if len(marks) > scannedMarks {
				filed++
			}
		}
		for _, order := range []markOrder{marksKeptOpen, marksByReach, marksReopened} {
			spelling := runSpelling{order: order}
			ahead := &marksAhead{nodes: nodes}
			var active []Mark
			for index, node := range nodes {
				next := spelledMarks(node, false, spelledAs{wwwBare: true})
				if kept := scanSharedOpenMarks(active, next); slices.ContainsFunc(next, func(mark Mark) bool { return containsSameMark(active[kept:], mark) }) {
					sharedFewer++
				}
				if index+2 < len(nodes) {
					first, second := spelledMarks(nodes[index+1], false, spelledAs{wwwBare: true}), spelledMarks(nodes[index+2], false, spelledAs{wwwBare: true})
					if carried := slices.DeleteFunc(slices.Clone(next), func(mark Mark) bool {
						return !containsSameMark(first, mark) || !containsSameMark(second, mark)
					}); len(carried) > 1 {
						equallyFar++
					}
				}
				gotNext, gotFollowing := orderMarks(active, next, ahead, index, spelledAs{wwwBare: true}, order)
				wantNext, wantFollowing := scanOrderMarks(active, spelledMarks(node, false, spelledAs{wwwBare: true}), nodes, index, false, true, spelling)
				if !reflect.DeepEqual(gotNext, wantNext) || !reflect.DeepEqual(gotFollowing, wantFollowing) {
					t.Fatalf("trial %d, order %d, text %d: orderMarks gave %v then %v, the scan %v then %v", trial, order, index, gotNext, gotFollowing, wantNext, wantFollowing)
				}
				active = gotNext
			}
		}
		for index := 1; index < len(nodes); index++ {
			for _, pair := range [][2]*Node{{nodes[index-1], nodes[index]}, {nodes[index], nodes[index-1]}} {
				if got, want := closesOrOpensDelimiterBeside(pair[0], pair[1]), scanClosesOrOpensDelimiterBeside(pair[0], pair[1]); got != want {
					t.Fatalf("trial %d, texts %d and %d: closesOrOpensDelimiterBeside is %v, the scan's %v", trial, index-1, index, got, want)
				}
			}
		}
	}
	if filed == 0 || sharedFewer == 0 || equallyFar == 0 {
		t.Fatalf("the runs hold %d texts whose marks a lookup files, %d texts after one that shares fewer than all of its open marks, and %d texts whose marks the next two carry equally far; want some of each", filed, sharedFewer, equallyFar)
	}
}

// One marksAhead serves every spelling of a run's marks (writeInlineNodes), so what it counts
// for one spelling must not answer another: a bare www link is written without its link mark
// where wwwBare holds, and a bare email link where the spelling's bareEmails holds. And where a
// mark's key is not exact, its reach is scanned, so two marks that share such a key but that
// sameMark tells apart reach apart. byReach orders each text of such runs as a scan of the texts
// after it does, under each spelling in turn on one marksAhead.
func TestOrderMarksByReachMatchesAScanUnderEverySpelling(t *testing.T) {
	t.Parallel()
	www := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("http://www.a.example")}}}
	mail := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("mailto:a@b.example")}}}
	emphasis := Mark{Type: "emphasis"}
	one := Mark{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": []int{1}}}}
	two := Mark{Type: "emphasis", Attrs: MarkAttrs{carried: carriedAttrs{"x": []int{2}}}}
	strong := Mark{Type: "strong"}
	text := func(text string, marks ...Mark) *Node { return &Node{Type: "text", Text: text, Marks: marks} }
	runs := [][]*Node{
		{text("x", emphasis, www), text("www.a.example", emphasis, www), text("y", www),
			text("z", emphasis, mail), text("a@b.example", emphasis, mail), text("w", mail)},
		{text("a", strong, one), text("b", strong, two), text("c", two)},
	}
	differs := func(nodes []*Node, a, b spelledAs) bool {
		for _, node := range nodes {
			if !reflect.DeepEqual(spelledMarks(node, false, a), spelledMarks(node, false, b)) {
				return true
			}
		}
		return false
	}
	if !differs(runs[0], spelledAs{wwwBare: true}, spelledAs{}) || !differs(runs[0], spelledAs{bareEmails: true}, spelledAs{}) {
		t.Fatal("the first run spells the same marks whether or not www and email links are written bare")
	}
	if keyOne, keyTwo := identityOf(one), identityOf(two); keyOne.exact || keyOne.key != keyTwo.key || sameMark(one, two) {
		t.Fatalf("%v and %v: keys %q and %q, exact %v, sameMark %v; want one inexact key that sameMark tells apart", one, two, keyOne.key, keyTwo.key, keyOne.exact, sameMark(one, two))
	}
	for run, nodes := range runs {
		ahead := &marksAhead{nodes: nodes}
		for _, wwwBare := range []bool{true, false} {
			for _, bareEmails := range []bool{false, true} {
				spelling := runSpelling{order: marksByReach, bareEmails: bareEmails}
				for index, node := range nodes {
					next := spelledMarks(node, false, spelledAs{wwwBare: wwwBare, bareEmails: bareEmails})
					gotNext, gotFollowing := orderMarks(nil, next, ahead, index, spelledAs{wwwBare: wwwBare, bareEmails: bareEmails}, marksByReach)
					wantNext, wantFollowing := scanOrderMarks(nil, next, nodes, index, false, wwwBare, spelling)
					if !reflect.DeepEqual(gotNext, wantNext) || !reflect.DeepEqual(gotFollowing, wantFollowing) {
						t.Fatalf("run %d, wwwBare %v, bareEmails %v, text %d: orderMarks gave %v then %v, the scan %v then %v", run, wwwBare, bareEmails, index, gotNext, gotFollowing, wantNext, wantFollowing)
					}
				}
			}
		}
	}
}

func TestOrderMarksByReachWithInterleavedRuns(t *testing.T) {
	const width = 13
	const pairs = 1 << width
	marks := make([]Mark, 2*pairs)
	runs := make(map[string]int, len(marks))
	for i := range marks {
		mark := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(strconv.Itoa(i))}}}
		marks[i] = mark
		id := identityOf(mark)
		if !id.exact {
			t.Fatalf("mark %d cannot be read from the reach cache", i)
		}
		runs[id.key] = 1 + int(bits.Reverse32(uint32(i/2))>>(32-width))
	}
	ahead := &marksAhead{
		nodes: []*Node{{Type: "text"}, {Type: "text"}},
		counted: map[spelledAs]*textsAhead{
			{}: {runs: []map[string]int{nil, runs}, exact: true},
		},
	}
	got := byReach(nil, marks, ahead, 0, spelledAs{})
	if len(got) != len(marks) {
		t.Fatalf("ordered %d marks, want %d", len(got), len(marks))
	}
	for i, mark := range got {
		want := 2*int(bits.Reverse32(uint32(pairs-1-i/2))>>(32-width)) + i%2
		if !sameMark(mark, marks[want]) {
			t.Fatalf("mark %d is not input mark %d", i, want)
		}
	}
}

// TestRenderWritesATextUnderManyMarksInNLogNWork guards against writing a paragraph under many
// marks in work that grows faster than n log n: by the exchange sort that orderByRank keeps for
// short lists, over the marks of one long text; by a lookup of a neighbour's marks that scans the
// marks under one key, over two texts whose marks each carry a value of their own or alternate
// between two values a coarser key would merge; by counting, for each text, how far its marks
// reach by reading the texts after it, over a staircase of texts; and by copying the text merged
// so far for each run merged, over many one-character texts under one mark.
func TestRenderWritesATextUnderManyMarksInNLogNWork(t *testing.T) {
	runLinearRow(t)
}

// manyMarksShapes renders texts under marks whose type names sort in another order than their
// ranks, so the ordering must move them: emphasis and strong, and strong, emphasis and
// strike_through; paragraphs of two and of three texts under marks alternating emphasis and
// strong, whose marks the renderer orders against each other's, with no values, with a value of
// each mark's own, and with values that alternate between a nested int64 1 and a nested float64
// 1; a paragraph of one-character texts under one strong mark; and orders a staircase of texts by
// reach.
func manyMarksShapes() []countedShape {
	alternating := []string{"emphasis", "strong"}
	return withLinearReadings([]countedShape{
		manyMarksShape("a text under marks alternating emphasis and strong", 1, nil, alternating...),
		manyMarksShape("a text under marks cycling strong, emphasis and strike_through", 1, nil, "strong", "emphasis", "strike_through"),
		manyMarksShape("two texts under marks alternating emphasis and strong, the second with a strike_through more", 2, nil, alternating...),
		manyMarksShape("three texts under marks alternating emphasis and strong, the middle without one strong", 3, nil, alternating...),
		manyMarksShape("two texts under marks alternating emphasis and strong, each with a value of its own", 2, func(i int) any { return strconv.Itoa(i) }, alternating...),
		manyMarksShape("two texts under marks alternating emphasis and strong, valued a nested int64 1 or float64 1 in turn", 2, func(i int) any {
			if i%4 < 2 {
				return map[string]any{"n": int64(1)}
			}
			return map[string]any{"n": 1.0}
		}, alternating...),
		sharedMarkShape(),
		staircaseShape(),
	}, manyMarksReadings)
}

// manyMarksShape is a paragraph of texts, each under size marks whose types cycle through types,
// mark i carrying value(i) as an unrecognized value where value is given: the tree
// ReadForRendering reads from live-editor texts whose marks are each its own attribute key, as the
// editor writes a record mark (`<type>--` and eight characters, which yattrToMarkName reads), with
// each text's marks sorted as the reader leaves them. With two texts, the second is under one
// strike_through more; with three, the middle one is under all but its last strong mark. The tree
// is built here rather than read, because the reader takes a text's keys in Go's map order, and a
// counted preparation must do the same work in both children. The operation is the server's
// render; a body character is a character of a key.
func manyMarksShape(shape string, texts int, value func(int) any, types ...string) countedShape {
	leaf := linearShape(shape, "RenderWithLayout", "mark")
	leaf.nLogNGrowth = true
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		characters := 0
		under := func(extra ...string) []Mark {
			marks := make([]Mark, 0, size+len(extra))
			for i := range size {
				mark := Mark{Type: types[i%len(types)]}
				if value != nil {
					mark.Attrs.carried = carriedAttrs{"x": value(i)}
				}
				marks = append(marks, mark)
			}
			for _, markType := range extra {
				marks = append(marks, Mark{Type: markType})
			}
			for i, mark := range marks {
				characters += len(fmt.Sprintf("%s--%08x", mark.Type, i))
			}
			return marks
		}
		lists := [][]Mark{under()}
		switch texts {
		case 2:
			lists = append(lists, under("strike_through"))
		case 3:
			middle := under()
			last := len(middle) - 1
			for middle[last].Type != "strong" {
				last--
			}
			lists = append(lists, slices.Delete(middle, last, last+1), under())
		}
		paragraph := &Node{Type: "paragraph"}
		for i, marks := range lists {
			sortMarks(marks)
			paragraph.Children = append(paragraph.Children, &Node{Type: "text", Text: string(rune('a' + i)), Marks: marks})
		}
		doc := &Node{Type: "doc", Children: []*Node{paragraph}}
		return size, characters, func() countedResult {
			markdown, _, _, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatalf("RenderWithLayout of %d texts under %d marks: %v", texts, size, err)
			}
			return countedResult{text: markdown, rendered: true}
		}
	}
	return leaf
}

// sharedMarkShape renders a paragraph of size one-character texts, each under one strong mark, as
// the reader leaves the characters of a live-editor text that each carry the mark under a key of
// their own. A body character is a text's character.
func sharedMarkShape() countedShape {
	leaf := linearShape("one-character texts under one strong mark", "RenderWithLayout", "text")
	leaf.nLogNGrowth = true
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		paragraph := &Node{Type: "paragraph"}
		for i := range size {
			paragraph.Children = append(paragraph.Children, &Node{Type: "text", Text: string(rune('a' + i%26)), Marks: []Mark{{Type: "strong"}}})
		}
		doc := &Node{Type: "doc", Children: []*Node{paragraph}}
		return size, size, func() countedResult {
			markdown, _, _, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatalf("RenderWithLayout of %d texts under one strong mark: %v", size, err)
			}
			return countedResult{text: markdown, rendered: true}
		}
	}
	return leaf
}

// staircaseShape orders under marksByReach the marks of each text of a paragraph of size texts, as
// the renderer does when that order is the spelling it tries: a first text under k links, k the
// square root of size, which end one text apart with the innermost first, and a strong mark from
// the second text to the last. Each link that ends leaves the strong mark outside the marks kept
// open, so byReach counts again how far it reaches. The sizes are 16 times apart, where counting
// each text's reach anew grows with the texts to the power 1.5 and n log n's bound is 46.2. A body
// character is a text's character.
func staircaseShape() countedShape {
	leaf := linearShape("a staircase of texts ordered by reach", "orderMarks", "text")
	leaf.nLogNGrowth = true
	leaf.sizes = [2]int{512, 8192}
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		steps := int(math.Sqrt(float64(size)))
		nodes := make([]*Node, size)
		for at := range nodes {
			var marks []Mark
			for step := range steps {
				if at <= steps-step {
					marks = append(marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(fmt.Sprintf("https://%d.example", step))}}})
				}
			}
			if at > 0 {
				marks = append(marks, Mark{Type: "strong"})
			}
			nodes[at] = &Node{Type: "text", Text: string(rune('a' + at%26)), Marks: marks}
		}
		return size, size, func() countedResult {
			ahead := &marksAhead{nodes: nodes}
			var active []Mark
			written := 0
			for index, node := range nodes {
				active, _ = orderMarks(active, spelledMarks(node, false, spelledAs{wwwBare: true}), ahead, index, spelledAs{wwwBare: true}, marksByReach)
				written += len(active)
			}
			return countedResult{text: fmt.Sprintf("ordered %d marks over %d texts", written, len(nodes))}
		}
	}
	return leaf
}

// Many-marks readings (Go 1.27.3).
var manyMarksReadings = map[string]linearReading{
	"a text under marks alternating emphasis and strong/RenderWithLayout":                                                  {2048, countedReading{past: 700.3799525669643, most: 693.5208740234375, pastMost: 2801.5198102678572, bytesPastMost: 3050.825892857143, targetC: 8.5, bytesTargetC: 8.5}},
	"a text under marks cycling strong, emphasis and strike_through/RenderWithLayout":                                      {2048, countedReading{past: 933.8142438616071, most: 919.9650268554688, pastMost: 3735.2569754464284, bytesPastMost: 3251.6071428571428, targetC: 9.66552734375, bytesTargetC: 9.66552734375}},
	"two texts under marks alternating emphasis and strong, the second with a strike_through more/RenderWithLayout":        {1024, countedReading{past: 12014.20326450893, most: 11840.352416992188, scanMost: 9.01953125, pastMost: 48056.81305803572, bytesPastMost: 49784.71428571428, targetC: 17.01171875, bytesTargetC: 17.01171875}},
	"three texts under marks alternating emphasis and strong, the middle without one strong/RenderWithLayout":              {512, countedReading{past: 46519.42494419643, most: 46128.418701171875, scanMost: 16.078125, pastMost: 152273.02494419643, bytesPastMost: 162626.70892857143, targetC: 25.5, bytesTargetC: 25.5}},
	"two texts under marks alternating emphasis and strong, each with a value of its own/RenderWithLayout":                 {256, countedReading{past: 15002.629464285714, most: 14850.841796875, scanMost: 9.078125, pastMost: 50351.02946428572, bytesPastMost: 142290.7330357143, targetC: 17.046875, bytesTargetC: 17.046875}},
	"two texts under marks alternating emphasis and strong, valued a nested int64 1 or float64 1 in turn/RenderWithLayout": {128, countedReading{past: 62592.45424107143, most: 62371.681640625, scanMost: 36.578125, pastMost: 80315.25424107144, bytesPastMost: 635574.5375, targetC: 17.09375, bytesTargetC: 17.09375}},
	"one-character texts under one strong mark/RenderWithLayout":                                                           {2048, countedReading{past: 108, most: 108.3662109375, pastMost: 432, bytesPastMost: 56.504464285714285, targetC: 0.5, bytesTargetC: 0.5}},
	"a staircase of texts ordered by reach/orderMarks":                                                                     {512, countedReading{past: 1774.5384114583333, most: 1730.117431640625, pastMost: 5691.338411458333, bytesPastMost: 18551.13125, targetC: 0.5, bytesTargetC: 0.5}},
}
