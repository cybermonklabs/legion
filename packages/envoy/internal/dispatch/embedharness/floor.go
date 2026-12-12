package embedharness

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
)

// The floors RC7 of dispatch://INFRA-5538 fits the similarity floor over: each hundredth from
// 0.00 to 0.90. A floor is written as its hundredths, an integer, so that a floor reads the same
// in a label, in a table and in a comparison (Floor.Value is the number search binds).
const (
	firstFittedFloor Floor = 0
	lastFittedFloor  Floor = 90
	// ControlFloor is 1.01, above any cosine similarity: no meaning row passes it, so a fused
	// answer at it is the keyword-only answer, which is the check cc-floor's negative control.
	// It is fused and never fitted.
	ControlFloor Floor = 101
)

// Floor is a similarity floor in hundredths: 25 is 0.25.
type Floor int

// Value is the floor as the number a meaning row's similarity is compared with.
func (f Floor) Value() float64 { return float64(f) / 100 }

// String is the floor to two decimal places, "0.25", as a saved run's label names it.
func (f Floor) String() string { return fmt.Sprintf("%d.%02d", int(f)/100, int(f)%100) }

// FloorOf is the floor of value, a number of at most two decimal places from 0 to 1.01.
func FloorOf(value float64) (Floor, error) {
	hundredths := math.Round(value * 100)
	if math.IsNaN(value) || math.Abs(value*100-hundredths) > 1e-6 || hundredths < 0 || hundredths > float64(ControlFloor) {
		return 0, fmt.Errorf("floor %v: a floor is a number of two decimal places from 0.00 to %s", value, ControlFloor)
	}
	return Floor(hundredths), nil
}

// FittedFloors is every floor the fit ranges over, in order: 0.00 to 0.90 by 0.01.
func FittedFloors() []Floor {
	floors := make([]Floor, 0, int(lastFittedFloor-firstFittedFloor)+1)
	for floor := firstFittedFloor; floor <= lastFittedFloor; floor++ {
		floors = append(floors, floor)
	}
	return floors
}

// FloorScore is what was measured at one floor: the agent part's nDCG@10 of the fused list on the
// tuning half, as score_set.py scores that floor's saved run, and the two counts of RC8 that
// TestRelatedRecallOnDuplicates gives the chosen model and text at that floor: the pairs whose
// earlier issue is open that the related-item check lists, and that count over every pair.
type FloorScore struct {
	Floor      Floor
	NDCG       float64
	OpenPairs  int
	EveryPairs int
}

// RelatedCounts is the two counts of RC8 for the current set (Cohere Embed v4, main's text and
// the floor 0.25), which a floor's counts must not fall below.
type RelatedCounts struct {
	OpenPairs  int
	EveryPairs int
}

// holds reports whether RC8 holds at score: the related-item check lists no fewer earlier issues
// than with the current set, by both counts.
func (c RelatedCounts) holds(score FloorScore) bool {
	return score.OpenPairs >= c.OpenPairs && score.EveryPairs >= c.EveryPairs
}

// FloorFit is the fitted floor with what the pull request shows beside it.
type FloorFit struct {
	// Chosen is the fitted floor's score.
	Chosen FloorScore
	// Refused is each floor whose nDCG@10 is above the chosen floor's, which RC8 therefore does
	// not hold at, the highest nDCG@10 first.
	Refused []FloorScore
}

// FitFloor chooses the similarity floor as RC7 says: of the floors where RC8 holds against
// current, the one with the highest nDCG@10; among those that tie, the one with the highest
// open-pair count; and among those that still tie, the lowest floor.
//
// It refuses a floor outside the fitted range, the control floor among them, a floor scored
// twice, an nDCG@10 that is no number, and a table where RC8 holds at no floor.
func FitFloor(scores []FloorScore, current RelatedCounts) (FloorFit, error) {
	seen := map[Floor]bool{}
	var holding []FloorScore
	for _, score := range scores {
		if score.Floor < firstFittedFloor || score.Floor > lastFittedFloor {
			return FloorFit{}, fmt.Errorf("fit the floor: %s is outside the fitted floors, %s to %s", score.Floor, firstFittedFloor, lastFittedFloor)
		}
		if seen[score.Floor] {
			return FloorFit{}, fmt.Errorf("fit the floor: %s is scored twice", score.Floor)
		}
		seen[score.Floor] = true
		if math.IsNaN(score.NDCG) || math.IsInf(score.NDCG, 0) {
			return FloorFit{}, fmt.Errorf("fit the floor: the nDCG@10 at %s is no number", score.Floor)
		}
		if current.holds(score) {
			holding = append(holding, score)
		}
	}
	if len(holding) == 0 {
		return FloorFit{}, errors.New("fit the floor: RC8 holds at no floor of the table")
	}
	chosen := slices.MinFunc(holding, func(a, b FloorScore) int {
		return cmp.Or(cmp.Compare(b.NDCG, a.NDCG), cmp.Compare(b.OpenPairs, a.OpenPairs), cmp.Compare(a.Floor, b.Floor))
	})
	fit := FloorFit{Chosen: chosen}
	for _, score := range scores {
		if score.NDCG > chosen.NDCG {
			fit.Refused = append(fit.Refused, score)
		}
	}
	slices.SortFunc(fit.Refused, func(a, b FloorScore) int {
		return cmp.Or(cmp.Compare(b.NDCG, a.NDCG), cmp.Compare(a.Floor, b.Floor))
	})
	return fit, nil
}
