package evals

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// legionFact is one Legion day row as the cases state it: `<slug> <series> <repo>: n=…`, with the
// value its fold reads (the share, the samples in ascending order, or the sum) and every count
// that is not zero, by name.
func legionFact(row DayRow) string {
	slug := strings.TrimPrefix(row.EvalID, row.ProjectKey+"/")
	repo := row.Repo
	if repo == "" {
		repo = "all"
	}
	value := ""
	switch {
	case row.Num != nil:
		value = fmt.Sprintf(" share=%g/%g", *row.Num, *row.Den)
	case row.Samples != nil:
		value = fmt.Sprintf(" samples=%v", slices.Sorted(slices.Values(row.Samples)))
	case row.Sum != nil:
		value = fmt.Sprintf(" sum=%g", *row.Sum)
	}
	for _, name := range slices.Sorted(maps.Keys(row.Counts)) {
		if row.Counts[name] != 0 {
			value += fmt.Sprintf(" %s=%g", name, row.Counts[name])
		}
	}
	return fmt.Sprintf("%s %s %s: n=%d via=%d%s", slug, row.Series, repo, row.N, row.ViaRepository, value)
}

// TestTheZeroLegionDayIsTheBuildersDayWithNoInput: ZeroLegionDay holds the all-repositories row of
// every series of the evals named, in every cut but the root figures' children cut, each n 0 with
// a zero value; the catalogue names every one of those and, beside them, the root figures'
// children cut, which the eval has and no day row is ever written of; it holds nothing of a slug
// of no Legion eval; and the Legion write refuses a row of a delivery eval before writing
// anything.
func TestTheZeroLegionDayIsTheBuildersDayWithNoInput(t *testing.T) {
	t.Parallel()
	day := at(5, 0, 0)
	zero := ZeroLegionDay("EVAL", day, legionDaySlugs...)
	series := 0
	for _, slug := range legionDaySlugs {
		series += len(seriesNames(entryOf(t, slug)))
	}
	if len(zero.Rows) != 3+21+18+3+9+21 || series != len(zero.Rows)+len(metrics.RootFigures) {
		t.Errorf("the zero day holds %d rows and the six evals %d series, want 75 rows and those 75 series with the %d root figures' children cut beside them",
			len(zero.Rows), series, len(metrics.RootFigures))
	}
	for _, row := range zero.Rows {
		fact := legionFact(row)
		slug := strings.TrimPrefix(row.EvalID, "EVAL/")
		nonzero := func(value *float64) bool { return value != nil && *value != 0 }
		if row.N != 0 || row.ViaRepository != 0 || row.Repo != "" || !row.Listed || !row.Day.Equal(day) ||
			nonzero(row.Sum) || nonzero(row.Num) || nonzero(row.Den) || nonzero(row.Max) || nonzero(row.LastValue) || len(row.Samples) != 0 ||
			slices.ContainsFunc(slices.Collect(maps.Values(row.Counts)), func(value float64) bool { return value != 0 }) ||
			strings.HasSuffix(row.Series, ":children") && slices.ContainsFunc(metrics.RootFigures, func(figure string) bool { return strings.HasPrefix(row.Series, figure+":") }) ||
			!slices.Contains(seriesNames(entryOf(t, slug)), row.Series) {
			t.Errorf("a zero row is %s (repo %q, listed %t, %s), want n 0 and a zero value in the all-repositories row of %s of a series the catalogue names",
				fact, row.Repo, row.Listed, row.Day.Format(time.DateOnly), day.Format(time.DateOnly))
		}
	}
	splitting := seriesNames(entryOf(t, SlugLegionSplitting))
	for _, figure := range metrics.RootFigures {
		if !slices.Contains(splitting, metrics.CutSeries(figure, metrics.ScopeRoots)) ||
			!slices.Contains(splitting, metrics.CutSeries(figure, metrics.ScopeChildren)) {
			t.Errorf("legion-splitting's series %v, want %s in all three cuts", splitting, figure)
		}
	}
	if got := ZeroLegionDay("EVAL", day, SlugDeployFrequency); len(got.Rows) != 0 {
		t.Errorf("the zero day of deploy-frequency holds %d Legion rows, want none", len(got.Rows))
	}

	r := newRig(t)
	refused := ProjectDay{Project: "EVAL", Day: day, Rows: []DayRow{{
		ProjectKey: "EVAL", EvalID: EvalID("EVAL", SlugDeployFrequency), Listed: true, DayPart: measures.DayPart{Series: "deploys", Day: day},
	}}}
	if err := r.registry.writeProjectDay(t.Context(), legionFamily, refused, testBuild, true); err == nil {
		t.Errorf("the Legion write took a deploy-frequency row, want it refused")
	}
	if got := r.count(t, `select count(*) from eval_days`); got != 0 {
		t.Errorf("the refused write left %d rows, want none", got)
	}
}
