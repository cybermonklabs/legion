package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// One search after another uses the same memory, so each answer is compared with that of a walk of its own.
func TestReachedByIsEachTestThatMentionsIt(t *testing.T) {
	random := rand.New(rand.NewPCG(9656, 1))
	found := 0
	for range 20 {
		b := &analysis.Binary{Path: "m"}
		for i := range 60 {
			id := fmt.Sprintf("m.f%d", i)
			if i%6 == 0 {
				id = fmt.Sprintf("m.TestT%d", i)
				b.Tests = append(b.Tests, fmt.Sprintf("TestT%d", i))
			}
			u := analysis.Use{ID: id}
			for range random.IntN(3) {
				u.Refs = append(u.Refs, int32(random.IntN(60)))
			}
			b.Uses = append(b.Uses, u)
		}
		r := newReach(b)
		for i := range b.Uses {
			var want []string
			for from := 0; from < len(b.Uses); from += 6 {
				if slices.Contains(analysis.Closure(b.Uses, int32(from)), int32(i)) {
					want = append(want, fmt.Sprintf("TestT%d", from))
				}
			}
			slices.Sort(want)
			if got := r.reachedBy(int32(i)); !slices.Equal(got, want) {
				t.Fatalf("%s is reached by %v, want %v", b.Uses[i].ID, got, want)
			}
			found += len(want)
		}
	}
	if found == 0 {
		t.Fatal("no test reached anything")
	}
}
