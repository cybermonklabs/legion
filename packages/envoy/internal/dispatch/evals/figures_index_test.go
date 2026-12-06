package evals

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// unindexedFigureGroup is newFigureGroup with no index of its parts: every range reads its ranks
// by selection across its days' lists (measures.MergedSamples), the fold the index answers alike,
// which TestTheIndexedFoldStoresTheFiguresTheSelectionFolds compares it with.
func unindexedFigureGroup(entry Entry, key int64, rows []WindowRow) *figureGroup {
	return figureGroupOf(entry, key, rows, false)
}

// indexedFoldEntry is slug's catalogued eval as project's, or, for "logged", a logged eval of one
// quantile series.
func indexedFoldEntry(t *testing.T, project, slug string) Entry {
	t.Helper()
	if slug == "logged" {
		id := EvalID(project, "latency")
		return Entry{Definition: Definition{EvalID: id, ProjectKey: project, Slug: "latency", Source: SourceLogged},
			Series: []Series{{EvalID: id, Series: "seconds", SeriesComputation: SeriesComputation{Role: RoleHeadline, Listed: true, Agg: AggQuantile}}}}
	}
	at := slices.IndexFunc(catalogue, func(entry catalogueEntry) bool { return entry.definition.Slug == slug })
	if at < 0 {
		t.Fatalf("the catalogue holds no %s", slug)
	}
	definition := catalogue[at].definition
	definition.EvalID, definition.ProjectKey = EvalID(project, slug), project
	series := slices.Clone(catalogue[at].series)
	for index := range series {
		series[index].EvalID = definition.EvalID
	}
	return Entry{Definition: definition, Series: series}
}

// TestTheIndexedFoldStoresTheFiguresTheSelectionFolds (dispatch://INFRA-2918, T33's recompute): the
// stored figures' fold reads every range's ranks from its group's index (newFigureGroup,
// measures.IndexSamples) where it read them by selection across the range's days (the group
// unindexedFigureGroup makes), and the two store the same figures, byte for byte. Over 130 days of
// rows drawn at random for every eval whose figures fold samples - the lead times (one of
// pull-request time to merge), the CI timings (production-deploy, staging-e2e, and pr-ci with its
// jobs' cells), failed-deploy-recovery, Legion work time in its cuts, and a logged quantile eval,
// once holding a -0 (which no index takes) - with days of no row, a row of no sample, of one, of one
// value repeated, values drawn from a few so ties stand at every rank, two deploy repositories'
// rows on one day (the union cut's), the two groups store the same bytes, the same oldest update
// and the same held, of every range of every one of FigureLengths ending on every day from the
// first through FigureLead days past the last, and of every day; and each range of a series with
// no -0 reads its ranks from the index.
func TestTheIndexedFoldStoresTheFiguresTheSelectionFolds(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(2918, 35))
	first := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	const span = 130
	pools := [][]float64{{4}, {0, 1, 1, 2}, {0.5, 1, 2, 3, 5, 8, 13, 21}, {1e-9, 0.1, 0.2, 0.30000000000000004, 0.3, 1e9}}
	samples := func(pool []float64) []float64 {
		switch random.IntN(6) {
		case 0:
			return nil
		case 1:
			return []float64{pool[random.IntN(len(pool))]}
		case 2:
			value := pool[random.IntN(len(pool))]
			return slices.Repeat([]float64{value}, 1+random.IntN(6))
		}
		drawn := make([]float64, 1+random.IntN(12))
		for index := range drawn {
			drawn[index] = pool[random.IntN(len(pool))]
		}
		return drawn
	}
	cases := []struct {
		slug     string
		negative bool
	}{
		{SlugMergeToProduction, false}, {SlugPROpenToMerge, false}, {SlugProductionDeploy, false}, {SlugStagingE2E, false},
		{SlugPRCI, false}, {SlugFailedDeployRecovery, false}, {SlugLegionWorkTime, false}, {"logged", false}, {"logged", true},
	}
	ranges := 0
	for _, one := range cases {
		entry := indexedFoldEntry(t, "INDEX", one.slug)
		var names []string
		for _, series := range entry.Series {
			names = append(names, series.Series)
		}
		if one.slug == SlugPRCI {
			names = append(names, measures.JobSeriesPrefix+"build", measures.JobSeriesPrefix+"lint")
		}
		pool := pools[random.IntN(len(pools))]
		var rows []WindowRow
		for at := range span {
			day := first.AddDate(0, 0, at)
			for _, name := range names {
				if random.IntN(7) == 0 {
					continue
				}
				repos := []string{"acme/deploy"}
				if random.IntN(5) == 0 {
					repos = append(repos, "acme/other")
				}
				for _, repo := range repos {
					drawn := samples(pool)
					if one.negative && at == span/2 {
						drawn = append(drawn, math.Copysign(0, -1))
					}
					succeeded := float64(len(drawn))
					part := measures.SamplesPart(day, name, drawn, map[string]float64{
						measures.CountSuccess: succeeded, measures.CountFailure: float64(random.IntN(3)), measures.CountCancelled: float64(random.IntN(2)),
					})
					rows = append(rows, WindowRow{Range: RangeWindow, EvalID: entry.Definition.EvalID, Part: part, deployRepo: repo,
						UpdatedAt: day.Add(time.Duration(random.IntN(1000)) * time.Minute)})
				}
			}
		}
		// copies is rows with samples of their own: a group sorts its rows' samples in place.
		copies := func() []WindowRow {
			copied := slices.Clone(rows)
			for index := range copied {
				copied[index].Part.Samples = slices.Clone(copied[index].Part.Samples)
			}
			return copied
		}
		key := foldKeyOf(entry)
		indexed, selected := newFigureGroup(entry, key, copies()), unindexedFigureGroup(entry, key, copies())
		what := fmt.Sprintf("%s (holding a -0 %t)", one.slug, one.negative)
		last := first.AddDate(0, 0, span-1)
		for _, n := range FigureLengths {
			for end := first.AddDate(0, 0, 1); !end.After(last.AddDate(0, 0, 1+FigureLead)); end = end.AddDate(0, 0, 1) {
				got, gotOldest, gotHeld := indexed.rangeFigure(n, end)
				want, wantOldest, wantHeld := selected.rangeFigure(n, end)
				if !slices.Equal(got, want) || !gotOldest.Equal(wantOldest) || gotHeld != wantHeld {
					t.Fatalf("%s: the %d days ending %s store %x (oldest %s, held %t) through the index and %x (oldest %s, held %t) by selection",
						what, n, end.Format(time.DateOnly), got, gotOldest, gotHeld, want, wantOldest, wantHeld)
				}
				r := rangeOf(n, end)
				for _, name := range names {
					merged := measures.MergedSamples(indexed.partsIn(r.From, r.To), name)
					if !one.negative && merged.Len() > 0 && !merged.Indexed() {
						t.Fatalf("%s: the %d days ending %s read the ranks of %s by selection, want from the index", what, n, end.Format(time.DateOnly), name)
					}
				}
				ranges++
			}
		}
		for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
			got, gotStamp, gotHeld := indexed.dayFigure(day)
			want, wantStamp, wantHeld := selected.dayFigure(day)
			if !slices.Equal(got, want) || gotStamp != wantStamp || gotHeld != wantHeld {
				t.Fatalf("%s: the day %s stores %x through the index and %x by selection", what, day.Format(time.DateOnly), got, want)
			}
		}
	}
	t.Logf("%d ranges of %d evals stored alike", ranges, len(cases))
}
