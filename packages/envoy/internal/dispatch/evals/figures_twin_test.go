package evals

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// TestAUnionCutOfOneDeployRepositoryIsFoldedOnceForBothCuts (dispatch://INFRA-2918, T33): a
// project that records one deploy repository folds into its union cut (`*`) the rows of that
// repository's cut, row for row, so the union group shares the repository's group
// (twinUnionCuts), and a plan of both cuts' ranges and days, folded on several workers, folds each
// range and day once and stores for each cut the bytes a fold of each cut's own group writes.
func TestAUnionCutOfOneDeployRepositoryIsFoldedOnceForBothCuts(t *testing.T) {
	t.Parallel()
	entry := Entry{Definition: Definition{EvalID: "EVAL/spend", ProjectKey: "EVAL", Source: SourceLogged},
		Series: []Series{{EvalID: "EVAL/spend", Series: "dollars", SeriesComputation: SeriesComputation{Role: RoleHeadline, Listed: true, Agg: AggQuantile}}}}
	first := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	rows := func() []WindowRow {
		var held []WindowRow
		for day := range 40 {
			for owner, value := range []float64{float64(day) + 0.5, 3 * float64(day%7)} {
				sum := value
				held = append(held, WindowRow{Range: RangeWindow, EvalID: entry.Definition.EvalID, owner: []string{"EVAL", ":acme/deploy|"}[owner],
					UpdatedAt: first.Add(time.Duration(day) * time.Hour), Part: measures.DayPart{Series: "dollars", Day: first.AddDate(0, 0, day), N: 1, Sum: &sum, Samples: []float64{value}}})
			}
		}
		return held
	}
	union := figureGroupKey{eval: entry.Definition.EvalID, figureCut: figureCut{repo: "", deployRepo: unionDeployRepo}}
	twin := figureGroupKey{eval: entry.Definition.EvalID, figureCut: figureCut{repo: "", deployRepo: "acme/deploy"}}
	key := foldKeyOf(entry)
	groups := map[figureGroupKey]*figureGroup{union: newFigureGroup(entry, key, rows()), twin: newFigureGroup(entry, key, rows())}
	reader := &groupReader{scope: figureScope{project: "EVAL"}, deployRepos: &DeployRepos{sources: []string{"acme/deploy"}}}
	reader.twinUnionCuts(groups)
	if groups[union] != groups[twin] || groups[twin].twin == nil {
		t.Fatalf("the union cut of a project that records one deploy repository does not share that repository's group")
	}
	apart := newFigureGroup(entry, key, rows())
	moved := []time.Time{first.AddDate(0, 0, 5), first.AddDate(0, 0, 6), first.AddDate(0, 0, 30)}
	through := first.AddDate(0, 0, 45)
	var plan figurePlan
	plan.add(groups[union], union, moved, through)
	plan.add(groups[twin], twin, moved, through)
	plan.sortByKey()
	if err := foldInChunks(len(plan.ranges)+len(plan.days), 4, plan.fold, nil, nil); err != nil {
		t.Fatal(err)
	}
	byKey := map[rangeFigureKey]rangeTarget{}
	for _, target := range plan.ranges {
		byKey[target.rangeFigureKey] = target
		figures, oldest, held := apart.rangeFigure(target.days, target.end)
		if !held || !target.held || string(figures) != string(target.figures) || !oldest.Equal(target.oldest) {
			t.Errorf("the range of %d days to %s of the cut %q folded %x (%t, %s), want the fold of its own group, %x (%t, %s)",
				target.days, target.end.Format(time.DateOnly), target.deployRepo, target.figures, target.held, target.oldest, figures, held, oldest)
		}
	}
	shared := 0
	for _, target := range plan.ranges {
		if target.deployRepo != unionDeployRepo {
			continue
		}
		other := target.rangeFigureKey
		other.deployRepo = twin.deployRepo
		if mate := byKey[other]; len(mate.figures) > 0 && &mate.figures[0] == &target.figures[0] {
			shared++
		}
	}
	if want := len(plan.ranges) / 2; shared != want || want == 0 {
		t.Errorf("%d of the union cut's %d ranges are the fold its twin's range holds, want every one, folded once", shared, want)
	}
	for _, target := range plan.days {
		figures, stamp, held := apart.dayFigure(target.day)
		if held != target.held || string(figures) != string(target.figures) || stamp != target.stamp {
			t.Errorf("the day %s of the cut %q folded %x (%d), want the fold of its own group, %x (%d)", target.day.Format(time.DateOnly), target.deployRepo,
				target.figures, target.stamp, figures, stamp)
		}
	}
	t.Logf("%d ranges and %d days of two cuts, each range folded once for both", len(plan.ranges), len(plan.days))
}
