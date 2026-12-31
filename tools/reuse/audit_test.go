package reuse

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"testing"
)

func reuseDecisions(n int) []Decision {
	decisions := make([]Decision, 0, n)
	for i := range n {
		unit := Unit{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", fmt.Sprintf("Test%d", i)}}
		rec := NewRecord(unit, Result{Kind: ResultPass}, fmt.Sprintf("run-%d", i), "commit", "full-suite", nil, true)
		decisions = append(decisions, Decision{Unit: unit, Reuse: true, Record: &rec, Reason: ReasonReused})
	}
	return decisions
}

func sampledIDs(decisions []Decision) []RecordID {
	ids := make([]RecordID, 0, len(decisions))
	for _, d := range decisions {
		ids = append(ids, d.Record.ID)
	}
	return ids
}

func TestSampleIsTheSameForOneSeed(t *testing.T) {
	t.Parallel()
	decisions := reuseDecisions(200)
	policy := SamplePolicy{Fraction: 0.3, Seed: "run-77"}
	first := sampledIDs(Sample(decisions, policy))
	second := sampledIDs(Sample(decisions, policy))
	if !slices.Equal(first, second) {
		t.Fatalf("two calls with one seed chose %v and %v", first, second)
	}
	if len(first) == 0 {
		t.Fatal("a fraction of 0.3 over 200 reused decisions chose none")
	}
}

func TestSampleChangesWithTheSeed(t *testing.T) {
	t.Parallel()
	decisions := reuseDecisions(200)
	one := sampledIDs(Sample(decisions, SamplePolicy{Fraction: 0.3, Seed: "run-77"}))
	other := sampledIDs(Sample(decisions, SamplePolicy{Fraction: 0.3, Seed: "run-78"}))
	if slices.Equal(one, other) {
		t.Fatalf("two seeds chose the same %d decisions", len(one))
	}
}

func TestSampleHoldsTheFraction(t *testing.T) {
	t.Parallel()
	const count = 4000
	const tolerance = 0.03
	decisions := reuseDecisions(count)
	for _, fraction := range []float64{0.05, 0.25, 0.5} {
		t.Run(fmt.Sprintf("%v", fraction), func(t *testing.T) {
			got := float64(len(Sample(decisions, SamplePolicy{Fraction: fraction, Seed: "audit"}))) / count
			if math.Abs(got-fraction) > tolerance {
				t.Fatalf("a fraction of %v over %d decisions sampled %v, outside %v", fraction, count, got, tolerance)
			}
		})
	}
}

func TestSampleTakesNoneAndAll(t *testing.T) {
	t.Parallel()
	decisions := reuseDecisions(500)
	if got := Sample(decisions, SamplePolicy{Fraction: 0, Seed: "audit"}); len(got) != 0 {
		t.Fatalf("a fraction of 0 sampled %d decisions, want none", len(got))
	}
	if got := Sample(decisions, SamplePolicy{Fraction: 1, Seed: "audit"}); len(got) != len(decisions) {
		t.Fatalf("a fraction of 1 sampled %d decisions, want all %d", len(got), len(decisions))
	}
}

func TestSampleNeverTakesADecisionThatRuns(t *testing.T) {
	t.Parallel()
	decisions := reuseDecisions(50)
	for i := range decisions {
		decisions[i].Reuse = false
		decisions[i].Reason = ReasonNoRecord
	}
	if got := Sample(decisions, SamplePolicy{Fraction: 1, Seed: "audit"}); len(got) != 0 {
		t.Fatalf("a fraction of 1 sampled %d decisions that run anyway, want none", len(got))
	}
}

func TestSamplePolicyValidRefusesAFractionOutsideTheRange(t *testing.T) {
	t.Parallel()
	for name, fraction := range map[string]float64{
		"below zero":   -0.1,
		"above one":    1.5,
		"not a number": math.NaN(),
	} {
		t.Run(name, func(t *testing.T) {
			if err := (SamplePolicy{Fraction: fraction, Seed: "audit"}).Valid(); err == nil {
				t.Fatalf("Valid of a fraction %v is nil", fraction)
			}
		})
	}
	if err := (SamplePolicy{Fraction: 0.5, Seed: "audit"}).Valid(); err != nil {
		t.Fatalf("Valid of a fraction inside the range: %v", err)
	}
}

func TestSampleReadsAFractionOutsideTheRangeAsTheNearestEnd(t *testing.T) {
	t.Parallel()
	decisions := reuseDecisions(100)
	if got := Sample(decisions, SamplePolicy{Fraction: -1, Seed: "audit"}); len(got) != 0 {
		t.Fatalf("a fraction below zero sampled %d decisions, want none", len(got))
	}
	if got := Sample(decisions, SamplePolicy{Fraction: 2, Seed: "audit"}); len(got) != len(decisions) {
		t.Fatalf("a fraction above one sampled %d decisions, want all %d", len(got), len(decisions))
	}
	if got := Sample(decisions, SamplePolicy{Fraction: math.NaN(), Seed: "audit"}); len(got) != 0 {
		t.Fatalf("a fraction that is not a number sampled %d decisions, want none", len(got))
	}
}

func TestShareOfEveryDigestIsBelowOne(t *testing.T) {
	t.Parallel()
	for name, sum := range map[string][]byte{
		"the largest digest":  bytes.Repeat([]byte{0xff}, sha256.Size),
		"the smallest digest": make([]byte, sha256.Size),
	} {
		t.Run(name, func(t *testing.T) {
			got := digestShare(sum)
			if got < 0 || got >= 1 {
				t.Fatalf("%s gives the share %v, outside [0,1), so a fraction of 1 leaves its decision unsampled", name, got)
			}
		})
	}
}
