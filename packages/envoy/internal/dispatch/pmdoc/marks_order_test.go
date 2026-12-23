package pmdoc

import (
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
// holds, in the exchange sort's order. Lists of one kind, of every kind, of links that differ only
// in their attributes, and of every length up to as many marks as a 1 MiB request names are
// generated, and some of them reorder ties, so a stable sort by rank fails here.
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
