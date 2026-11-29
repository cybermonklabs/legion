package evals

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// TestARepositorysCutReadsAZeroOfEachSeriesItsDayHoldsNoRowOf: R12's repository cut (cutZeros,
// withZeros), which counts a cut's days by the eval, "one row per measure per day"
// (dispatch://INFRA-2916/comment/354d442b-ee5c-4d48-8c6a-d876d23be7d7): a repository's day that
// holds a row of a computed Legion eval reads each series of it the day holds no row of as that
// series' zero part (zeroLegionParts), n 0; a day that holds no row of the eval reads no data, a
// point of no series. The project's own cut folds no zero part.
//
// legion-splitting's day rows of a window of three days, every series' first day the window's
// first, are read through SeriesValuesOf, with no database: on the first day a part of
// hours_without_children (A) alone, on the second parts of A and of hours_without_children:roots
// (B), and nothing on the third. Read in the cut of acme/alpha, B reads n 2 over the window, the
// second day's samples alone, its first day's zero part adding none, and a point on the first day
// (n 0, its zero part) and on the second; A reads n 4 over the window, its samples of both days,
// and a point on each of the first two days; no series reads a point on the third. Read as the
// project's own rows (repo ""), B reads a point on the second day alone.
//
// Red when cutZeros answers no zero part for any cut: in the cut of acme/alpha B then answers a
// point on the second day alone, and reads no value of n there or over the window (the roots cut
// then holds no part of roots:roots, so its fold has no root figure); A reads no value of n over
// the window either.
func TestARepositorysCutReadsAZeroOfEachSeriesItsDayHoldsNoRowOf(t *testing.T) {
	t.Parallel()
	catalogued := entryOf(t, SlugLegionSplitting)
	entry := Entry{Definition: catalogued.definition, Series: catalogued.series}
	days := []time.Time{at(3, 0, 0), at(4, 0, 0), at(5, 0, 0)}
	first, second, third := days[0].Format(time.DateOnly), days[1].Format(time.DateOnly), days[2].Format(time.DateOnly)
	window := Range{From: days[0], To: days[2].AddDate(0, 0, 1)}
	a, b := metrics.SeriesHoursWithoutChildren, metrics.CutSeries(metrics.SeriesHoursWithoutChildren, metrics.ScopeRoots)
	firsts := map[string]time.Time{}
	for _, series := range entry.Series {
		firsts[series.Series] = days[0]
	}
	const repo = "acme/alpha"

	// read is the eval's values over the window of its rows stored under cut, by series: A on the
	// first day, A and B on the second, nothing on the third.
	read := func(cut string) map[string]SeriesValues {
		t.Helper()
		id := EvalID("EVAL", SlugLegionSplitting)
		row := func(day time.Time, series string, samples ...float64) WindowRow {
			return WindowRow{Range: RangeWindow, EvalID: id, Part: measures.SamplesPart(day, series, samples, nil), owner: "EVAL", repo: cut}
		}
		rows := []WindowRow{row(days[0], a, 1, 2, 4), row(days[1], a, 3), row(days[1], b, 5, 7)}
		values := map[string]SeriesValues{}
		for _, value := range SeriesValuesOf(entry, rows, firsts, window, nil) {
			values[value.Series.Series] = value
		}
		for _, series := range []string{a, b} {
			if _, found := values[series]; !found {
				t.Fatalf("the read of the cut %q states no %s of %s", cut, series, SlugLegionSplitting)
			}
		}
		return values
	}
	// pointDays is the days of value's per-day array, in its order.
	pointDays := func(value SeriesValues) []string {
		answered := []string{}
		for _, point := range value.Days {
			answered = append(answered, point.Day)
		}
		return answered
	}
	// pointN is value's n on day, and whether its per-day array holds day.
	pointN := func(value SeriesValues, day string) (*float64, bool) {
		index := slices.IndexFunc(value.Days, func(point DayPoint) bool { return point.Day == day })
		if index < 0 {
			return nil, false
		}
		return value.Days[index].Statistics["n"], true
	}

	values := read(repo)
	if n := values[b].Window["n"]; n == nil || *n != 2 {
		t.Errorf("the cut of %s reads %s's n over the window as %s, want 2, its second day's samples alone, with its first day's zero part adding none",
			repo, b, showValue(n))
	}
	if got, want := pointDays(values[b]), []string{first, second}; !slices.Equal(got, want) {
		t.Errorf("the cut of %s answers %s on the days %v, want %v: the first day, which holds a row of the eval and none of %s, as its zero part",
			repo, b, got, want, b)
	}
	for _, day := range []struct {
		day  string
		want float64
	}{{first, 0}, {second, 2}} {
		if n, found := pointN(values[b], day.day); found && (n == nil || *n != day.want) {
			t.Errorf("the cut of %s reads %s's n on %s as %s, want %g", repo, b, day.day, showValue(n), day.want)
		}
	}
	if n := values[a].Window["n"]; n == nil || *n != 4 {
		t.Errorf("the cut of %s reads %s's n over the window as %s, want 4, its samples of both days", repo, a, showValue(n))
	}
	if got, want := pointDays(values[a]), []string{first, second}; !slices.Equal(got, want) {
		t.Errorf("the cut of %s answers %s on the days %v, want %v", repo, a, got, want)
	}
	for series, value := range values {
		if _, found := pointN(value, third); found {
			t.Errorf("the cut of %s answers %s on %s, which holds no row of the eval, want no point", repo, series, third)
		}
	}

	own := read("")
	if got, want := pointDays(own[b]), []string{second}; !slices.Equal(got, want) {
		t.Errorf("the project's own rows answer %s on the days %v, want %v: the project's own cut folds no zero part", b, got, want)
	}
	t.Logf("the cut of %s answers %s on %v and %s on %v; the project's own rows answer %s on %v",
		repo, a, pointDays(values[a]), b, pointDays(values[b]), b, pointDays(own[b]))
}
