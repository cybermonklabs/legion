package main

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestThePlacesOfAChangeGiveTheNewText(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	vocabulary := []string{"gate", "road", "é", "日本", "gates", "**gate**", "", "\n", "🜂x"}
	text := func(size int) []string {
		out := make([]string, size)
		for index := range out {
			out[index] = vocabulary[random.IntN(len(vocabulary))]
		}
		return out
	}
	several := 0
	for round := range 3000 {
		near = []int{0, 1, 20, 200}[round%4]
		old := text(random.IntN(80))
		next := slices.Clone(old)
		for range random.IntN(6) {
			at := random.IntN(len(next) + 1)
			next = slices.Replace(next, at, min(at+random.IntN(3), len(next)), text(random.IntN(3))...)
		}
		a, b := strings.Join(old, " "), strings.Join(next, " ")
		changes := textChanges(a, b)
		if got := changedText(a, changes); got != b {
			t.Fatalf("near %d: %q to %q by %v gives %q", near, a, b, changes, got)
		}
		if len(changes) > 1 {
			several++
		}
		places := placesIn(a, b, near)
		for index := 1; index < len(places); index++ {
			if places[index].old.from < places[index-1].old.to+near {
				t.Fatalf("near %d: %v and %v stand nearer than that", near, places[index-1], places[index])
			}
		}
	}
	if several < 500 {
		t.Fatalf("only %d of the texts changed in several places", several)
	}
}

func TestOneWordInManyIsOnePlace(t *testing.T) {
	old := strings.Repeat("the gate and the road and the river by the gate ", 40) + "one " + strings.Repeat("the road and the gate ", 40)
	next := strings.Replace(old, "one", "two", 1)
	if got := placesIn(old, next, 1); len(got) != 1 || old[got[0].old.from:got[0].old.to] != "one" {
		t.Fatalf("one other word gives %v", got)
	}
}

func TestTheSizeOfAChange(t *testing.T) {
	for _, tc := range []struct {
		old, next             string
		span, changed, places int
	}{
		{"a b c", "a b c", 0, 0, 0},
		{"a b c", "a x c", 1, 1, 1},
		{"a b c d e f", "a x c d e y", 9, 2, 2},
		{"a b c", "a b new words c", 10, 10, 1},
	} {
		if span, changed, places := changeSize(tc.old, tc.next); span != tc.span || changed != tc.changed || places != tc.places {
			t.Errorf("%q to %q: %d, %d, %d", tc.old, tc.next, span, changed, places)
		}
	}
}

func TestChangesStandAtWholeCharacters(t *testing.T) {
	block := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "a🙂b"}, {Type: "text", Text: "🙂", Marks: []pmdoc.Mark{{Type: "strong"}}}}}
	for from, want := range map[int]int{1: 1, 2: 2, 3: 2, 4: 4, 5: 5, 6: 5, 7: 7} {
		changes := []oneChange{{from, from, ""}}
		atCharacters(block, changes)
		if changes[0].From != want {
			t.Errorf("%d: %d, not %d", from, changes[0].From, want)
		}
	}
}

func TestTheCellsOfATableAreFoundBetweenItsUprightLines(t *testing.T) {
	text := "> | a | b |\n> | --- | --- |\n> | one \\| two |  |\n> | x | y `\\|` |"
	var got []string
	for _, cell := range cellsOf(text) {
		got = append(got, text[cell.from:cell.to])
	}
	if want := []string{"a", "b", "one \\| two", "", "x", "y `\\|`"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLettersThatStandTwiceWhateverSignsStandAroundThemHoldNoStretch(t *testing.T) {
	for _, one := range []struct {
		text, stretch string
		want          bool
	}{
		{"the \\*seven gates by a river", "*seven gates", true},
		{"the \\*seven gates by *seven gates* now", "*seven gates", false},
		{"the \\*seven gates by [seven `gates`](https://example.com) now", "*seven gates", false},
		{"the \\*seven gates by [a road](https://example.com/a \"on seven gates now\")", "*seven gates", false},
		{"the \\*seven gates <b title=\"seven gates\"> now", "*seven gates", false},
		{"- the \\*seven gates\n- seven **gates**", "*seven gates", false},
		{"the gate, *", "*", false},
	} {
		got, err := pmdoc.Parse(one.text)
		if err != nil {
			t.Fatal(err)
		}
		if is := lettersOf(got.Children[0]).holdOnce(one.stretch); is != one.want {
			t.Errorf("%q in %q: %t, want %t", one.stretch, one.text, is, one.want)
		}
	}
}
