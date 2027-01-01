package recallsecond

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

const recallDepth = 100

const lastControlDepth = 10

// ExactRow is one row of the exact read. Row tells rows apart as the guide's
// order of the reference does, so it has to hold the project beside the id.
type ExactRow[K comparable] struct {
	Row      K
	Distance float64
}

// NoScore says why a query has no recall. It is empty where the query has one.
type NoScore string

const (
	// NoRowToFind is a query whose exact read has no row. The guide gives this
	// no fixed code, so the word is this package's own.
	NoRowToFind NoScore = "no_row_to_find"
	// ReferenceCutShort is a query whose walk returned 100 rows while the exact
	// read has fewer, so that the number of its rows is no divisor.
	ReferenceCutShort NoScore = "reference_cut_short"
)

// QueryRecall is the recall at 100 of one query.
type QueryRecall struct {
	Hits    int
	Divisor int
	Recall  float64
	NoScore NoScore
	Unfound int
}

// RecallOfQuery scores one walk against the exact read, which may be the whole
// read or only its first 100 rows with their ties, in any order. The walk's
// rows are in the walk's own order. A search that failed has no row.
func RecallOfQuery[K comparable](exact []ExactRow[K], walk []K) (QueryRecall, error) {
	distances := make([]float64, len(exact))
	distanceOf := make(map[K]float64, len(exact))
	for i, row := range exact {
		if math.IsNaN(row.Distance) {
			return QueryRecall{}, errors.New("a row of the exact read has no distance")
		}
		distances[i] = row.Distance
		distanceOf[row.Row] = row.Distance
	}
	if len(distanceOf) < len(exact) {
		return QueryRecall{}, errors.New("a row stands twice in the exact read")
	}
	slices.Sort(distances)

	top := walk[:min(len(walk), recallDepth)]
	var result QueryRecall
	seen := make(map[K]bool, len(top))
	for _, row := range top {
		if seen[row] {
			continue
		}
		seen[row] = true
		distance, found := distanceOf[row]
		if !found {
			result.Unfound++
		} else if len(exact) <= recallDepth || distance <= distances[recallDepth-1] {
			result.Hits++
		}
	}

	switch {
	case len(top) == recallDepth && len(exact) < recallDepth:
		result.NoScore = ReferenceCutShort
	case len(exact) == 0:
		result.NoScore = NoRowToFind
	default:
		result.Divisor = min(len(exact), recallDepth)
		result.Recall = float64(result.Hits) / float64(result.Divisor)
	}
	return result, nil
}

// Floor is what a form or a control has to meet. The guide's is a mean of 0.99
// and a lowest of 0.94.
type Floor struct{ Mean, Lowest float64 }

// Met takes the numbers before they are rounded for print. A value less than
// 1e-9 below its limit counts as at the limit, because a sum of recalls is
// rounded.
func (f Floor) Met(mean, lowest float64) bool {
	const slack = 1e-9
	return f.Mean-mean < slack && f.Lowest-lowest < slack
}

// ControlSearch is the search of one query at one depth of a control.
type ControlSearch struct {
	Recall  QueryRecall
	Failed  bool
	OffPlan bool
}

// ControlDepth is one step of a control, with every search that it ran.
type ControlDepth struct {
	L, D     int
	Searches []ControlSearch
}

// ControlOutcome is what a control says of its form.
type ControlOutcome string

const (
	// ControlMissed is a control that fell below the floor, so the form's pass
	// stands.
	ControlMissed ControlOutcome = "missed"
	// ControlNeverMissed makes the form no_proof.
	ControlNeverMissed ControlOutcome = "control_never_missed"
	// ControlIncomplete makes the form invalid.
	ControlIncomplete ControlOutcome = "control_incomplete"
	// ControlEmpty makes the form invalid.
	ControlEmpty ControlOutcome = "empty_control"
	// ControlCutShort makes the form invalid. The guide gives the code for a
	// form's own walks and scores the controls in the same way.
	ControlCutShort ControlOutcome = "reference_cut_short"
)

// ControlResult is the end of a control.
type ControlResult struct {
	End          int
	Scored       int
	Mean, Lowest float64
	Outcome      ControlOutcome
}

// ControlOfForm judges the control of one form from its depths, in the order in
// which they ran and with the step noshort as one of them. A control that
// neither missed nor reached L and D of 10 has no outcome in the guide, so it
// is an error.
func ControlOfForm(floor Floor, depths []ControlDepth) (ControlResult, error) {
	if len(depths) == 0 {
		return ControlResult{}, errors.New("the control has no depth")
	}
	for i, depth := range depths {
		result := judgeDepth(floor, depth.Searches)
		result.End = i
		if result.Outcome == "" && depth.L == lastControlDepth && depth.D == lastControlDepth {
			result.Outcome = ControlNeverMissed
		}
		if result.Outcome != "" {
			return result, nil
		}
	}
	last := depths[len(depths)-1]
	return ControlResult{}, fmt.Errorf("the control stops at L %d and D %d without a miss", last.L, last.D)
}

func judgeDepth(floor Floor, searches []ControlSearch) ControlResult {
	result := ControlResult{Lowest: 1}
	var sum float64
	var incomplete, cutShort bool
	for _, search := range searches {
		incomplete = incomplete || search.Failed || search.OffPlan
		cutShort = cutShort || search.Recall.NoScore == ReferenceCutShort
		if search.Recall.Divisor > 0 {
			result.Scored++
			sum += search.Recall.Recall
			result.Lowest = min(result.Lowest, search.Recall.Recall)
		}
	}
	if result.Scored == 0 || cutShort {
		result = ControlResult{}
	} else {
		result.Mean = sum / float64(result.Scored)
	}

	switch {
	case incomplete:
		result.Outcome = ControlIncomplete
	case cutShort:
		result.Outcome = ControlCutShort
	case result.Scored == 0:
		result.Outcome = ControlEmpty
	case !floor.Met(result.Mean, result.Lowest):
		result.Outcome = ControlMissed
	}
	return result
}
