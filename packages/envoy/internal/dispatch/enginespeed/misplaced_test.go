package main

import (
	"math/rand/v2"
	"testing"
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
