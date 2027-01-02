package main

import (
	"math/rand/v2"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAPlaceIsNotMovedToTheSameWordsElsewhere(t *testing.T) {
	text := "| the | the |\n| --- | --- |\n| a | b |"
	w, moved := &writer{random: rand.New(rand.NewPCG(1, 1))}, 0
	for range 2000 {
		at := w.misplacedSeat(span{8, 11}, text)
		if at != (span{8, 11}) {
			moved++
		}
		if words := trimmed(at, text); words == (span{2, 5}) {
			t.Fatalf("the second cell was moved to the first, %v", at)
		}
	}
	if moved < 1000 {
		t.Errorf("only %d of 2000 places were moved", moved)
	}
}

func TestAParagraphWithABlankBeforeItsFirstLetterHasNoPlace(t *testing.T) {
	for _, one := range []struct {
		words, text string
		has         bool
	}{
		{"  every rain", "&#x20; every rain", false},
		{"& every rain", "& every rain", false},
		{"*every rain", `\*every rain`, true},
		{"every rain ", "every rain&#x20;", true},
	} {
		block := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: one.words}}}
		place, has := seatsOf(block, one.text).place(0)
		if has != one.has || has && place != (span{0, len(one.text)}) {
			t.Errorf("%q, written %q, has the place %v, %v", one.words, one.text, place, has)
		}
	}
}

func TestABlockThatBeginsWithFEFFIsFoundInAnyDepth(t *testing.T) {
	text := func(words string) *pmdoc.Node { return &pmdoc.Node{Type: "text", Text: words} }
	in := func(kind string, child *pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: kind, Children: []*pmdoc.Node{child}}
	}
	if !beginsWithFEFF(in("blockquote", in("paragraph", text("\ufeffrain")))) {
		t.Error("the sign at the start of a quotation is not found")
	}
	if beginsWithFEFF(in("paragraph", text("rain\ufeff"))) || beginsWithFEFF(&pmdoc.Node{Type: "paragraph"}) {
		t.Error("a block that does not begin with the sign is found")
	}
}
