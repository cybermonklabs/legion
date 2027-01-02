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
