//go:build leanlink

package leanfixture

import (
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
)

func FuzzAnswer(f *testing.F) {
	f.Fuzz(func(t *testing.T, n uint32) {
		if got, want := GoAnswer(n), Answer(n); got != want {
			t.Fatalf("GoAnswer(%d) = %d, the Lean model answers %d", n, got, want)
		}
	})
}

func TestFixedSeeds(t *testing.T) {
	seeds := os.Getenv("LEGION_MODEL_SEEDS")
	if seeds == "" {
		t.Skip("LEGION_MODEL_SEEDS is unset: the models runner gives the depth's seeds")
	}
	for _, field := range strings.Split(seeds, ",") {
		seed, err := strconv.ParseUint(field, 0, 64)
		if err != nil {
			t.Fatalf("seed %q: %v", field, err)
		}
		r := rand.New(rand.NewPCG(seed, seed))
		for range 1000 {
			n := r.Uint32()
			if got, want := GoAnswer(n), Answer(n); got != want {
				t.Fatalf("seed %d: GoAnswer(%d) = %d, the Lean model answers %d", seed, n, got, want)
			}
		}
	}
}
