package evals

import (
	"fmt"
	"iter"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legion/seriescut"
)

// seriesFoldCase is one eval and cut whose stored figures the two tests below fold: slug's eval
// (indexedFoldEntry), or "logged2", a logged eval of a quantile series and a sum; in the
// project's own cut (repo ""), or in a repository's, which folds the zero part of each series a
// day holds no row of (cutZeros); union adds rows of a second deploy repository and of an owner
// key beside the project's on some days, so a day holds several rows of one series; selection
// folds the group with no index too (unindexedFigureGroup).
type seriesFoldCase struct {
	slug      string
	repo      string
	union     bool
	selection bool
}

// seriesFoldGroup is one case's group of random rows, with no index where indexed is false.
type seriesFoldGroup struct {
	what    string
	group   *figureGroup
	first   time.Time
	last    time.Time
	indexed bool
}

// seriesFoldGroups is a group of 100 days of rows drawn at random for each case: each listed series
// of the eval (and of legion-phase-time the bar of a role the deployment defines, in each cut,
// which no catalogue lists) on five days of six, each row a part of samples and of every named
// count the Legion folds read, with a numerator and a denominator, every value drawn from a few
// whose sums depend on the order they are added in (0.1, 0.2 and 0.3 among them).
func seriesFoldGroups(t *testing.T) []seriesFoldGroup {
	t.Helper()
	random := rand.New(rand.NewPCG(2918, 4))
	first := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	const span = 100
	pools := [][]float64{{0.5, 1, 2, 3, 5, 8, 13, 21}, {1e-9, 0.1, 0.2, 0.30000000000000004, 0.3, 1e9}, {0, 1, 1, 2}}
	var countNames []string
	for segment := range (metrics.Segments{}).ByName() {
		countNames = append(countNames, string(segment))
	}
	countNames = append(countNames, metrics.CountIssues, metrics.CountChildren, measures.CountSuccess)
	cases := []seriesFoldCase{
		{slug: SlugLegionPhaseTime, selection: true},
		{slug: SlugLegionPhaseTime, repo: "acme/deploy"},
		{slug: SlugLegionPhaseTime, union: true},
		{slug: SlugLegionIdleTime, repo: "acme/deploy"},
		{slug: SlugLegionWorkTime, union: true, selection: true},
		{slug: SlugLegionSlotWait},
		{slug: SlugLegionRework, repo: "acme/deploy"},
		{slug: SlugLegionSplitting, union: true},
		{slug: SlugMergeToProduction},
		{slug: "logged2", selection: true},
	}
	var groups []seriesFoldGroup
	for _, one := range cases {
		var entry Entry
		if one.slug == "logged2" {
			id := EvalID("SERIES", "latency")
			entry = Entry{Definition: Definition{EvalID: id, ProjectKey: "SERIES", Slug: "latency", Source: SourceLogged}, Series: []Series{
				{EvalID: id, Series: "seconds", SeriesComputation: SeriesComputation{Role: RoleHeadline, Listed: true, Agg: AggQuantile}},
				{EvalID: id, Series: "requests", SeriesComputation: SeriesComputation{Role: RoleHeadline, Listed: true, Agg: AggSum}},
			}}
		} else {
			entry = indexedFoldEntry(t, "SERIES", one.slug)
		}
		var names []string
		for _, series := range entry.Series {
			if series.Listed {
				names = append(names, series.Series)
			}
		}
		if one.slug == SlugLegionPhaseTime {
			for _, cut := range seriescut.Cuts {
				names = append(names, seriescut.CutSeries("deployer", cut))
			}
		}
		pool := pools[random.IntN(len(pools))]
		draw := func() float64 { return pool[random.IntN(len(pool))] }
		var rows []WindowRow
		for at := range span {
			day := first.AddDate(0, 0, at)
			for _, name := range names {
				if random.IntN(6) == 0 {
					continue
				}
				keys := [][2]string{{"", ""}}
				if one.union && random.IntN(3) == 0 {
					keys = append(keys, [2]string{"", "acme/other"}, [2]string{"OWNER", ""})
				}
				for _, key := range keys {
					drawn := make([]float64, random.IntN(5))
					for index := range drawn {
						drawn[index] = draw()
					}
					counts := map[string]float64{}
					for _, count := range countNames {
						counts[count] = draw()
					}
					part := measures.SamplesPart(day, name, drawn, counts)
					num, den := draw(), draw()
					part.Num, part.Den = &num, &den
					rows = append(rows, WindowRow{Range: RangeWindow, EvalID: entry.Definition.EvalID, Part: part,
						owner: key[0], repo: one.repo, deployRepo: key[1], UpdatedAt: day.Add(time.Duration(random.IntN(1000)) * time.Minute)})
				}
			}
		}
		what := fmt.Sprintf("%s (repository %q, union %t)", one.slug, one.repo, one.union)
		key := foldKeyOf(entry)
		groups = append(groups, seriesFoldGroup{what: what, group: newFigureGroup(entry, key, seriesFoldCopies(rows)),
			first: first, last: first.AddDate(0, 0, span-1), indexed: true})
		if one.selection {
			groups = append(groups, seriesFoldGroup{what: what + " by selection", group: unindexedFigureGroup(entry, key, seriesFoldCopies(rows)),
				first: first, last: first.AddDate(0, 0, span-1)})
		}
	}
	return groups
}

// seriesFoldCopies is rows with samples of their own: a group sorts its rows' samples in place.
func seriesFoldCopies(rows []WindowRow) []WindowRow {
	copied := slices.Clone(rows)
	for index := range copied {
		copied[index].Part.Samples = slices.Clone(copied[index].Part.Samples)
	}
	return copied
}

// seriesFoldRanges is each range of every one of FigureLengths ending on every day from the
// group's first through FigureLead days past its last.
func seriesFoldRanges(one seriesFoldGroup) iter.Seq[Range] {
	return func(yield func(Range) bool) {
		for _, n := range FigureLengths {
			for end := one.first.AddDate(0, 0, 1); !end.After(one.last.AddDate(0, 0, 1+FigureLead)); end = end.AddDate(0, 0, 1) {
				if !yield(rangeOf(n, end)) {
					return
				}
			}
		}
	}
}

// TestEachSeriesOwnPartsFoldTheFiguresTheWholeRangeFolds (dispatch://INFRA-2918, cut 4): a stored
// figure's range folds each series from that series' parts of its days alone (figureGroup.window,
// measures.PartsBySeries), where it folded every series from every part of the range, each fold
// passing over the parts of the others (FoldStatistics over the range's parts, measures.EveryPart,
// which a read of the day rows still folds). Over 100 days of random rows of every Legion eval, in
// the project's cut, in a repository's with its zero parts and in a union of deploy repositories
// and an owner key, of a lead time and of a logged eval of two series, through the index and by
// selection, the two folds encode the same figures, byte for byte, of every range of every one of
// FigureLengths ending on every day from the first through FigureLead days past the last: each
// adds the same parts in the same order.
func TestEachSeriesOwnPartsFoldTheFiguresTheWholeRangeFolds(t *testing.T) {
	t.Parallel()
	ranges := 0
	for _, one := range seriesFoldGroups(t) {
		group := one.group
		for r := range seriesFoldRanges(one) {
			got := encodeFigures(foldStatistics(group.entry.Definition, group.listed, group.window(r.From, r.To), r), nil)
			want := encodeFigures(FoldStatistics(group.entry.Definition, group.listed, group.partsIn(r.From, r.To), r), nil)
			if !slices.Equal(got, want) {
				t.Fatalf("%s: the %s..%s range folds %x from each series' own parts and %x from every part of the range",
					one.what, r.From.Format(time.DateOnly), r.To.Format(time.DateOnly), got, want)
			}
			ranges++
		}
	}
	t.Logf("%d ranges folded alike", ranges)
}

// visitedParts is a set of parts (measures.SeriesParts) that counts the parts it answers each series'
// fold: of each series, the parts of that series and those of any other.
type visitedParts struct {
	parts   measures.SeriesParts
	own     map[string]int
	foreign map[string]int
}

func (v *visitedParts) Of(series string) []measures.DayPart {
	parts := v.parts.Of(series)
	for index := range parts {
		if parts[index].Series == series {
			v.own[series]++
		} else {
			v.foreign[series]++
		}
	}
	return parts
}

func (v *visitedParts) Series() iter.Seq[string] {
	return v.parts.Series()
}

// TestEachSeriesFoldOfARangeVisitsItsOwnPartsAlone (dispatch://INFRA-2918, cut 4): the fold of a
// stored figure's range visits, for each series, that series' parts of the range and no part of
// another series. Over the groups TestEachSeriesOwnPartsFoldTheFiguresTheWholeRangeFolds folds, each
// range's folds (foldStatistics over figureGroup.window, as rangeFigureOver folds it) are handed
// the parts each series' fold reads through a set that counts them: no series' fold is handed a
// part of another series, and each read of a series is handed every one of its parts of the
// range's days, a whole multiple of how many those are. Folded from every part of the range, each
// series' fold passed over the parts of every other series of the range, of every cut.
func TestEachSeriesFoldOfARangeVisitsItsOwnPartsAlone(t *testing.T) {
	t.Parallel()
	for _, one := range seriesFoldGroups(t) {
		if !one.indexed {
			continue
		}
		group := one.group
		visited, held := 0, 0
		for r := range seriesFoldRanges(one) {
			in := map[string]int{}
			for _, part := range group.partsIn(r.From, r.To) {
				in[part.Series]++
			}
			counted := &visitedParts{parts: group.window(r.From, r.To), own: map[string]int{}, foreign: map[string]int{}}
			foldStatistics(group.entry.Definition, group.listed, counted, r)
			for series, foreign := range counted.foreign {
				t.Fatalf("%s: the fold of %s over %s..%s visited %d parts of other series beside its %d own, of the range's %d parts",
					one.what, series, r.From.Format(time.DateOnly), r.To.Format(time.DateOnly), foreign, counted.own[series], len(group.partsIn(r.From, r.To)))
			}
			for series, own := range counted.own {
				if in[series] == 0 || own%in[series] != 0 {
					t.Fatalf("%s: the fold of %s over %s..%s visited %d of its parts, and the range holds %d",
						one.what, series, r.From.Format(time.DateOnly), r.To.Format(time.DateOnly), own, in[series])
				}
				visited += own
			}
			held += len(group.partsIn(r.From, r.To))
		}
		t.Logf("%s: its ranges' folds visited %d parts, each of its own series, of the %d the ranges hold", one.what, visited, held)
	}
}
