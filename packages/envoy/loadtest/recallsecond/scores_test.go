package recallsecond

import (
	"math"
	"slices"
	"testing"
)

type key struct{ project, id string }

func exactRows(n int) []ExactRow[int] {
	rows := make([]ExactRow[int], n)
	for i := range rows {
		rows[i] = ExactRow[int]{Row: i + 1, Distance: float64(i+1) / 1000}
	}
	return rows
}

func numbers(first, last int) []int {
	rows := []int{}
	for n := first; n <= last; n++ {
		rows = append(rows, n)
	}
	return rows
}

func tied(rows []ExactRow[int], last int) []ExactRow[int] {
	at := rows[len(rows)-last-1].Distance
	for i := len(rows) - last; i < len(rows); i++ {
		rows[i].Distance = at
	}
	return rows
}

func TestRecallOfQuery(t *testing.T) {
	cases := map[string]struct {
		exact []ExactRow[int]
		walk  []int
		want  QueryRecall
	}{
		"each row found": {
			exactRows(100), numbers(1, 100),
			QueryRecall{Hits: 100, Divisor: 100, Recall: 1},
		},
		"a row tied with the 100th is a hit": {
			tied(exactRows(102), 2), append(numbers(1, 99), 102),
			QueryRecall{Hits: 100, Divisor: 100, Recall: 1},
		},
		"a row past the ties of a whole read is no hit": {
			append(tied(exactRows(102), 2), ExactRow[int]{Row: 103, Distance: 0.5}), append(numbers(1, 99), 103),
			QueryRecall{Hits: 99, Divisor: 100, Recall: 0.99},
		},
		"a row held twice is one hit": {
			exactRows(100), append(numbers(1, 99), 99),
			QueryRecall{Hits: 99, Divisor: 100, Recall: 0.99},
		},
		"a small reference divides by its own rows": {
			exactRows(49), append(numbers(1, 46), 46),
			QueryRecall{Hits: 46, Divisor: 49, Recall: 46.0 / 49},
		},
		"a walk with fewer rows than its reference has a score": {
			exactRows(100), numbers(1, 50),
			QueryRecall{Hits: 50, Divisor: 100, Recall: 0.5},
		},
		"a search that failed has the score 0": {
			exactRows(10), nil,
			QueryRecall{Divisor: 10},
		},
		"only the top 100 of a longer walk counts": {
			exactRows(100), append(append(numbers(1, 99), 500), 100),
			QueryRecall{Hits: 99, Divisor: 100, Recall: 0.99, Unfound: 1},
		},
		"an empty reference has no score": {
			nil, nil,
			QueryRecall{NoScore: NoRowToFind},
		},
		"an empty reference beside a short walk has no score": {
			nil, numbers(1, 3),
			QueryRecall{NoScore: NoRowToFind, Unfound: 3},
		},
		"a reference cut short by a row held twice has no score": {
			exactRows(99), append(numbers(1, 99), 99),
			QueryRecall{Hits: 99, NoScore: ReferenceCutShort},
		},
		"a reference cut short by a row that the read lacks has no score": {
			exactRows(99), append(numbers(1, 99), 500),
			QueryRecall{Hits: 99, NoScore: ReferenceCutShort, Unfound: 1},
		},
		"an empty reference beside a walk of 100 rows was cut short": {
			nil, numbers(1, 100),
			QueryRecall{NoScore: ReferenceCutShort, Unfound: 100},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			slices.Reverse(c.exact)
			before := slices.Clone(c.exact)
			got, err := RecallOfQuery(c.exact, c.walk)
			if err != nil || got != c.want {
				t.Errorf("got %+v, %v, want %+v", got, err, c.want)
			}
			if !slices.Equal(c.exact, before) {
				t.Error("the exact rows changed")
			}
		})
	}
}

func TestRecallOfQueryTellsProjectsApart(t *testing.T) {
	exact := []ExactRow[key]{{key{"a", "1"}, 0.1}, {key{"b", "1"}, 0.1}}
	got, err := RecallOfQuery(exact, []key{{"a", "1"}})
	if want := (QueryRecall{Hits: 1, Divisor: 2, Recall: 0.5}); err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
}

func TestRecallOfQueryRefuses(t *testing.T) {
	for name, exact := range map[string][]ExactRow[int]{
		"a row that stands twice in the exact read": {{1, 0.1}, {1, 0.2}},
		"a distance that is no number":              {{1, math.NaN()}},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := RecallOfQuery(exact, []int{1}); err == nil {
				t.Errorf("got %+v, want an error", got)
			}
		})
	}
}

var guideFloor = Floor{Mean: 0.99, Lowest: 0.94}

func searches(recalls ...float64) []ControlSearch {
	all := make([]ControlSearch, len(recalls))
	for i, recall := range recalls {
		all[i].Recall = QueryRecall{Divisor: 100, Recall: recall}
	}
	return all
}

func twenty(first, rest float64) []ControlSearch {
	return searches(append([]float64{first}, slices.Repeat([]float64{rest}, 19)...)...)
}

func TestControlOfForm(t *testing.T) {
	met, missed := twenty(1, 1), twenty(0.5, 1)
	failed := append(searches(1), ControlSearch{Recall: QueryRecall{Divisor: 100}, Failed: true})
	offPlan := append(searches(1), ControlSearch{Recall: QueryRecall{Hits: 100, Divisor: 100, Recall: 1}, OffPlan: true})
	empty := []ControlSearch{{Recall: QueryRecall{NoScore: NoRowToFind}}, {Recall: QueryRecall{NoScore: NoRowToFind}}}
	cut := append(searches(0.5), ControlSearch{Recall: QueryRecall{Hits: 99, NoScore: ReferenceCutShort}})

	cases := map[string]struct {
		depths []ControlDepth
		want   ControlResult
	}{
		"ends at the first depth that misses": {
			[]ControlDepth{{75, 200, met}, {37, 100, missed}, {18, 50, met}, {10, 10, met}},
			ControlResult{End: 1, Scored: 20, Mean: 0.975, Lowest: 0.5, Outcome: ControlMissed},
		},
		"ends at a miss of noshort at the counted depths": {
			[]ControlDepth{{150, 400, missed}},
			ControlResult{End: 0, Scored: 20, Mean: 0.975, Lowest: 0.5, Outcome: ControlMissed},
		},
		"never misses": {
			[]ControlDepth{{20, 25, met}, {10, 12, met}, {10, 10, met}},
			ControlResult{End: 2, Scored: 20, Mean: 1, Lowest: 1, Outcome: ControlNeverMissed},
		},
		"a mean of exactly 0.99 meets the floor": {
			[]ControlDepth{{10, 10, twenty(0.99, 0.99)}},
			ControlResult{Scored: 20, Mean: 0.99, Lowest: 0.99, Outcome: ControlNeverMissed},
		},
		"a lowest of exactly 0.94 meets the floor": {
			[]ControlDepth{{10, 10, twenty(0.94, 1)}},
			ControlResult{Scored: 20, Mean: 0.997, Lowest: 0.94, Outcome: ControlNeverMissed},
		},
		"46 of 49 misses although it prints as 0.94": {
			[]ControlDepth{{10, 10, twenty(46.0/49, 1)}},
			ControlResult{Scored: 20, Mean: (19 + 46.0/49) / 20, Lowest: 46.0 / 49, Outcome: ControlMissed},
		},
		"a mean below 0.99 misses with each query above 0.94": {
			[]ControlDepth{{10, 10, twenty(0.98, 0.99)}},
			ControlResult{Scored: 20, Mean: 0.9895, Lowest: 0.98, Outcome: ControlMissed},
		},
		"less than 1e-9 below a limit counts as at it": {
			[]ControlDepth{{10, 10, twenty(0.94-5e-10, 1)}},
			ControlResult{Scored: 20, Mean: 0.997, Lowest: 0.94, Outcome: ControlNeverMissed},
		},
		"2e-9 below a limit misses": {
			[]ControlDepth{{10, 10, twenty(0.94-2e-9, 1)}},
			ControlResult{Scored: 20, Mean: 0.997, Lowest: 0.94, Outcome: ControlMissed},
		},
		"a query without a score is left out": {
			[]ControlDepth{{10, 10, append(searches(1, 0.98), empty...)}},
			ControlResult{Scored: 2, Mean: 0.99, Lowest: 0.98, Outcome: ControlNeverMissed},
		},
		"a failed search is no miss": {
			[]ControlDepth{{20, 20, met}, {10, 10, failed}},
			ControlResult{End: 1, Scored: 2, Mean: 0.5, Lowest: 0, Outcome: ControlIncomplete},
		},
		"a search off its plan ends a control that meets the floor": {
			[]ControlDepth{{20, 20, offPlan}, {10, 10, missed}},
			ControlResult{End: 0, Scored: 2, Mean: 1, Lowest: 1, Outcome: ControlIncomplete},
		},
		"a search off its plan at the last depth is no control that never missed": {
			[]ControlDepth{{10, 10, offPlan}},
			ControlResult{Scored: 2, Mean: 1, Lowest: 1, Outcome: ControlIncomplete},
		},
		"a failed search beside queries without a row is incomplete": {
			[]ControlDepth{{20, 20, append(slices.Clone(empty), ControlSearch{Recall: QueryRecall{NoScore: NoRowToFind}, Failed: true})}},
			ControlResult{Outcome: ControlIncomplete},
		},
		"no query has a row to find": {
			[]ControlDepth{{20, 20, empty}},
			ControlResult{Outcome: ControlEmpty},
		},
		"a reference cut short leaves no mean": {
			[]ControlDepth{{20, 20, met}, {10, 10, cut}},
			ControlResult{End: 1, Outcome: ControlCutShort},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ControlOfForm(guideFloor, c.depths)
			near := math.Abs(got.Mean-c.want.Mean) < 1e-8 && math.Abs(got.Lowest-c.want.Lowest) < 1e-8
			if err != nil || !near || got.End != c.want.End || got.Scored != c.want.Scored || got.Outcome != c.want.Outcome {
				t.Errorf("got %+v, %v, want %+v", got, err, c.want)
			}
		})
	}
}

func TestControlOfFormRefuses(t *testing.T) {
	for name, depths := range map[string][]ControlDepth{
		"a control without a depth":           nil,
		"a control that stops at a met floor": {{20, 20, searches(1)}, {10, 12, searches(1)}},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ControlOfForm(guideFloor, depths); err == nil {
				t.Errorf("got %+v, want an error", got)
			}
		})
	}
}

func TestControlOfFormTakesItsFloor(t *testing.T) {
	got, err := ControlOfForm(Floor{Mean: 0.5, Lowest: 0.4}, []ControlDepth{{10, 10, searches(0.4, 0.6)}})
	if err != nil || got.Outcome != ControlNeverMissed {
		t.Errorf("got %+v, %v, want %s", got, err, ControlNeverMissed)
	}
}
