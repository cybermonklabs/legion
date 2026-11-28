package evals

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/survival/fold"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// An eval read states each listed series' statistics for a range of days: the figures a card
// shows and a target judges, a judge naming one as `<series>.<stat>`. They are folded from the
// stored day rows of the range (DayWindowIn), never from the population again (R12):
//
//   - a computed eval through the one fold its source names (computedSources), which is the fold
//     the delivery and Legion routes answer through too (R7), so one rule has one statement;
//   - a logged eval through each series' own fold, its agg (aggStatistics), since no function
//     computes it.
//
// computedSources is keyed by computed source and holds the fold and headline.
// The items route has its own source table for the rows it lists (api.evalComputedItems).
// Every seeded eval names a source with both, which init checks when the
// package starts, so a computed eval whose fold or headline is missing fails every binary and
// every test that links this package rather than reading "no data" on a page.

// Statistics is one series' figures over one range, by name. A figure the range holds no value of
// is nil: "no data", never 0.
type Statistics map[string]*float64

// seriesFold folds an eval's day parts of one range into the statistics of each of series, by
// series name; days is the range, whole UTC days, which a per-day figure divides by. A series the
// fold has no figure of answers an empty Statistics.
type seriesFold func(parts []measures.DayPart, days Range, series []string) map[string]Statistics

// computedSource is what a computed eval's source names in this package: the fold of its day
// parts, the exported function the source names read out as statistics; and its headline, the
// statistic it states a series by, given the series' name before its cut, which is one the fold
// states of that series (TestEveryCatalogueSeriesIsStatedByItsHeadline holds each to it).
type computedSource struct {
	fold     seriesFold
	headline func(series string) string
}

// computedSources is each computed eval's fold and headline, by its source.
var computedSources = map[string]computedSource{
	SourceFoldDeployFrequency:  {oneSeries(measures.SeriesDeploys, deployFrequencyStatistics), stated("per_day")},
	SourceFoldDeployRunSuccess: {oneSeries(measures.SeriesRuns, deployRunSuccessStatistics), stated("rate")},
	SourceFoldLeadTime:         {oneSeries(measures.SeriesMinutes, leadTimeStatistics), stated("median")},
	SourceFoldReworkShare:      {oneSeries(measures.SeriesPRs, reworkShareStatistics), stated("rate")},
	SourceFoldChangeFailRate:   {oneSeries(measures.SeriesPerDeploy, changeFailRateStatistics), stated("rate")},
	SourceFoldRecovery:         {oneSeries(measures.SeriesMinutes, recoveryStatistics), stated("median")},
	SourceFoldReworkRate:       {oneSeries(measures.SeriesReworkDeploys, reworkRateStatistics), stated("rate")},
	SourceFoldTiming:           {oneSeries(measures.SeriesMinutes, timingStatistics), stated("median")},
	// unowned-p0's day rows are the counts at the day's last refresh, the project's and each
	// repository's (WriteUnownedP0Day); a window reads its newest day's, the sum of that day's rows.
	SourceListUnownedP0: {oneSeries(SeriesUnownedP0, unownedP0Statistics), stated("value")},
	SourceFoldWorkTime:  {byCut(metrics.FoldWorkTime, workTimeStatistics), stated("median")},
	SourceFoldPhaseTime: {byCut(metrics.FoldPhaseTime, phaseTimeStatistics), stated("median_per_issue")},
	SourceFoldIdleTime:  {byCut(metrics.FoldIdleTime, idleTimeStatistics), stated("median")},
	SourceFoldSlotWait:  {byCut(metrics.FoldSlotWait, slotWaitStatistics), stated("median")},
	SourceFoldRework: {byCut(metrics.FoldRework, reworkStatistics), func(series string) string {
		if series == metrics.SeriesSentBack {
			return "share"
		}
		return "median"
	}},
	SourceFoldSplitting: {byCut(metrics.FoldSplitting, splittingStatistics), func(series string) string {
		if series == metrics.SeriesHoursWithChildren || series == metrics.SeriesHoursWithoutChildren {
			return "median"
		}
		return "issues"
	}},
	// The code evals' rows are each group's series and the status series (code_days.go): a group
	// series states its share, and status its measured days.
	SourceFoldSurvival:        {codeFold(fold.FoldSurvival, fold.SeriesSurvival), codeHeadline},
	SourceFoldPostMergeRework: {codeFold(fold.FoldRework, fold.SeriesRework, fold.SeriesIteration, fold.SeriesNoIssue, fold.SeriesOther), codeHeadline},
}

// Every catalogue eval's source has its fold and its headline: checked once, when the package
// starts.
func init() {
	for _, entry := range catalogue {
		if source, held := computedSources[entry.definition.Source]; !held || source.fold == nil || source.headline == nil {
			panic("evals: the catalogue eval " + entry.definition.Slug + " names the source " +
				entry.definition.Source + ", for which computedSources holds no fold and headline")
		}
	}
}

// FoldStatistics is the statistics of each of series over parts, the day parts of one range of
// days of definition's eval (those of other evals are passed over): by the fold definition's
// source names for a computed eval, by each series' agg for a logged one. A computed eval whose
// source names no fold of this package (one an older build's catalogue seeded, under a source this
// build no longer holds) answers no figure. A figure the fold leaves outside what a float holds
// has no value: each day row holds finite parts (the readings write refuses a row that would not,
// CodeReadingDayOverflow), but the parts of a range of days can still sum past the largest float,
// and no read could answer that figure.
func FoldStatistics(definition Definition, series []Series, parts []measures.DayPart, days Range) map[string]Statistics {
	var folded map[string]Statistics
	source, held := computedSources[definition.Source]
	switch {
	case definition.Computed() && held:
		names := make([]string, len(series))
		for index, one := range series {
			names[index] = one.Series
		}
		folded = source.fold(parts, days, names)
	case definition.Computed():
		folded = make(map[string]Statistics, len(series))
		for _, one := range series {
			folded[one.Series] = Statistics{}
		}
	default:
		folded = make(map[string]Statistics, len(series))
		if len(series) <= 1 {
			for _, one := range series {
				folded[one.Series] = aggStatistics(one.Agg, parts, one.Series)
			}
			break
		}
		bySeries := make(map[string][]measures.DayPart, len(series))
		for _, part := range parts {
			bySeries[part.Series] = append(bySeries[part.Series], part)
		}
		for _, one := range series {
			folded[one.Series] = aggStatistics(one.Agg, bySeries[one.Series], one.Series)
		}
	}
	return writable(folded)
}

// writable is folded with every figure outside what a float holds made nil, in place: no answer
// can write one.
func writable(folded map[string]Statistics) map[string]Statistics {
	for _, stats := range folded {
		for name, value := range stats {
			if value != nil && (math.IsInf(*value, 0) || math.IsNaN(*value)) {
				stats[name] = nil
			}
		}
	}
	return folded
}

// SeriesValues is one listed series of an eval as a read states it: its current definition, its
// statistics over the window, over the compare range (null with none) and the change from the
// compare range to the window (each statistic the window's less the compare range's, null where
// either has no value; null with no compare range); data_since, the first day the series holds a
// day row (YYYY-MM-DD, null for a series with none), before which a range reads "no data", every
// statistic null; via_repository, how many of the rows the window's day rows count reached the
// project through a repository rather than an issue; days, the window's per-day array of a
// headline series ([] for a control series, and in a list read for a series drawn by role alone,
// ListDays): one point per day that holds a part of it, a repository cut's zero part of it among
// them (cutZeros); compare_days, the compare range's per-day array in the same shape, which a page
// draws as a second series beside days ([] where days answers none; null with no
// compare range); and narrowed, the filters the read narrowed the series by beyond its window and
// its repositories, by key: the delivery timeline's facets and its search (dispatch://INFRA-2918,
// R21), a series so narrowed built from the stored single records when it was read
// (ComputeAtRead), and null for a series folded from the stored rows.
type SeriesValues struct {
	Series
	Window        Statistics `json:"window"`
	Compare       Statistics `json:"compare"`
	Change        Statistics `json:"change"`
	DataSince     *string    `json:"data_since"`
	ViaRepository int        `json:"via_repository"`
	Days          []DayPoint `json:"days"`
	CompareDays   []DayPoint `json:"compare_days"`
	Narrowed      []string   `json:"narrowed"`
}

// DayPoint is one day of a headline series' per-day array: the day (YYYY-MM-DD, UTC) and the
// series' statistics over that day's rows alone, through the same fold as the window's.
type DayPoint struct {
	Day        string     `json:"day"`
	Statistics Statistics `json:"statistics"`
}

// Days is which of an eval's headline series a read answers the per-day arrays of (SeriesValues'
// days and compare_days); a control series answers none in any read.
type Days uint8

const (
	// AllDays answers every headline series' per-day arrays: an eval's own read
	// (GET /api/v1/projects/{key}/evals/{slug}).
	AllDays Days = iota
	// ListDays answers every headline series' but those of a series a computed eval's catalogue
	// entry draws by role alone (drawnByRole: the 39 by-role series of legion-phase-time and
	// legion-idle-time), which answer days and compare_days empty, as a control series does, and
	// their window and compare figures as before (dispatch://INFRA-2918, D25 step 5): the list read,
	// the read across projects and the live evals view, whose answers the tab's first paint reads.
	// No reader of a list draws those days, and they were about half of its per-day bytes.
	ListDays
)

// answersDays reports whether a read of days answers the per-day arrays of series, a listed
// series of definition's eval: a headline series', and under ListDays none of a series
// definition's catalogue entry draws by role alone.
func answersDays(definition Definition, series Series, days Days) bool {
	return series.Role == RoleHeadline && (days == AllDays || !drawnByRole(definition, series.Series))
}

// dayArrays is those of headline, an eval's headline series (listedAndHeadline), whose per-day
// arrays a read of days answers (answersDays): headline itself where every one of them answers.
func dayArrays(definition Definition, headline []Series, days Days) []Series {
	silent := func(series Series) bool { return !answersDays(definition, series, days) }
	if !slices.ContainsFunc(headline, silent) {
		return headline
	}
	return slices.DeleteFunc(slices.Clone(headline), silent)
}

// SeriesValuesOf is each listed series of entry with its values over rows, the eval's day rows of
// window and of compare, the compare range, nil for none (DayWindowIn), and firsts, each series'
// first day (FirstDaysIn); the per-day arrays of those of its headline series days names
// (answersDays), which alone it folds day by day. A range that starts before a series' first day,
// or a series with no first day at all, reads "no data": every statistic of that range null,
// whatever rows the range holds; each range's per-day array still answers each day that holds a
// row (R12). In a repository's cut, each day that holds a row of the eval also folds the zero part
// of each series of it the day holds no row of (cutZeros, withZeros): in the window, in the compare
// range and in each day's own fold.
//
// It folds the rows in the one order every fold of them takes (sortWindowRows), which it sorts rows
// into in place, as the stored figures are folded (figures.go, newFigureGroup), so a fold whose
// sums depend on the order of its parts answers the stored figures' bits whatever order the read's
// plan answered its rows in, and a read of the stored figures (StoredFigures.SeriesValues) answers
// what this does, bit for bit.
func SeriesValuesOf(entry Entry, rows []WindowRow, firsts map[string]time.Time, window Range, compare *Range, days Days) []SeriesValues {
	listed, headline := listedAndHeadline(entry)
	sortWindowRows(rows)
	var windowParts, compareParts []measures.DayPart
	via := map[string]int{}
	for _, row := range rows {
		part := row.Part
		if row.Range == RangeCompare {
			compareParts = append(compareParts, part)
			continue
		}
		windowParts = append(windowParts, part)
		via[part.Series] += part.ViaRepository
	}
	definition := entry.Definition
	zeros := cutZeros(definition, rows)
	windowParts, compareParts = withZeros(windowParts, zeros), withZeros(compareParts, zeros)
	windowed := FoldStatistics(definition, listed, windowParts, window)
	var compared map[string]Statistics
	if compare != nil {
		compared = FoldStatistics(definition, listed, compareParts, *compare)
	}
	drawn := dayArrays(definition, headline, days)
	return valuesOf(definition, listed, windowed, via, compared, dailyFolds(definition, drawn, windowParts),
		dailyFolds(definition, drawn, compareParts), firsts, window, compare, days)
}

// dailyFolds is each day of parts, one range's parts of definition's eval in day order (a
// repository cut's zero parts among them, withZeros), folded alone by the same fold as the range
// (foldDay), for the per-day arrays of headline, the headline series a read answers them of
// (dayArrays), in day order: each day's parts are one run of them. With no such series it is none.
func dailyFolds(definition Definition, headline []Series, parts []measures.DayPart) []dayFold {
	if len(headline) == 0 {
		return nil
	}
	var daily []dayFold
	for from := 0; from < len(parts); {
		to := dayEnd(parts, from)
		day := parts[from].Day
		daily = append(daily, dayFold{day: day, folded: foldDay(definition, headline, parts[from:to], day)})
		from = to
	}
	return daily
}

// sortWindowRows sorts rows in place into the one order a read of the day rows (SeriesValuesOf),
// the stored figures (newFigureGroup) and a rebuild's overlay of staged rows (readOverlayGroups)
// all fold them in: by day, and within a day by the key each row is stored under (WindowRow.owner),
// then by its repository (WindowRow.repo), then by its deploy repository (WindowRow.deployRepo)
// and then by its series. A day of one series can hold several rows: a project's own row and an
// owner key's (owners.go), in the cut of the project's default repository its own row of the
// repository and its own row stored under legionfacts.DefaultRepo (repoCut), and in a project's
// union cut rows of several deploy repositories. No two rows of one eval and range share all five,
// so the order is total, and a sum of floats, whose bits depend on the order of its parts (1e16,
// -1e16 and 1 sum to 1 in that order and to 0 in another), answers the same bits whatever order the
// database answered the rows in.
func sortWindowRows(rows []WindowRow) {
	slices.SortFunc(rows, func(a, b WindowRow) int {
		if order := a.Part.Day.Compare(b.Part.Day); order != 0 {
			return order
		}
		return cmp.Or(strings.Compare(a.owner, b.owner), strings.Compare(a.repo, b.repo),
			strings.Compare(a.deployRepo, b.deployRepo), strings.Compare(a.Part.Series, b.Part.Series))
	})
}

// foldDay is the fold of parts, one day's parts of definition's eval (a repository cut's zero parts
// among them, withZeros), of each of headline, its headline series, that holds a part that day,
// over that day alone: a day of a headline series' per-day array, which a read of the day rows
// (SeriesValuesOf) and the stored figures (figureGroup.dayFigure) both answer through it. With no
// headline series it is empty.
func foldDay(definition Definition, headline []Series, parts []measures.DayPart, day time.Time) map[string]Statistics {
	kept := map[string]Statistics{}
	if len(headline) == 0 {
		return kept
	}
	folded := FoldStatistics(definition, headline, parts, Range{From: day, To: day.AddDate(0, 0, 1)})
	for _, series := range headline {
		if holds(parts, series.Series) {
			kept[series.Series] = folded[series.Series]
		}
	}
	return kept
}

// dayFold is one day of a range that holds a row of the eval: the fold of that day's parts alone of
// each headline series that holds a part that day (foldDay).
type dayFold struct {
	day    time.Time
	folded map[string]Statistics
}

// cutZeros is the zero parts a fold of rows, definition's eval's rows of one cut, folds beside them
// (withZeros): where definition is a computed Legion eval and rows are of a repository's cut, the
// part of each series its zero day builds (zeroLegionParts), and none otherwise. A read that names
// repositories answers the repository each row is stored under (WindowRow.repo), and every row of
// the project's own cut is stored under "". R12 counts a cut's day by the eval ("one row per
// measure per day"): on a day the cut holds a row of the eval, the eval has input there, so a
// series of it the day holds no row of, because the repository's part of it was empty and is
// stored as no row (repositoryRows), reads as the zero part the all-repositories row stores for it
// (dispatch://INFRA-2916/comment/354d442b-ee5c-4d48-8c6a-d876d23be7d7). A series the zero day
// builds no part of, such as the children cut of legion-splitting's root figures, gets none and
// keeps reading "no data". The project's own cut needs none: from the eval's first input day on,
// its rows hold every series the zero day builds on every day (ProjectDay.WithZeros). Nor does a
// delivery or CI eval: each of those with day rows lists one series (pr-ci's job series are
// unlisted, and the folds read listed rows alone), so a repository's day that holds a row of the
// eval holds a row of that series; change-fail-rate, which lists three, has no rows.
func cutZeros(definition Definition, rows []WindowRow) []measures.DayPart {
	if len(rows) == 0 || rows[0].repo == "" || !definition.Computed() {
		return nil
	}
	return zeroLegionParts(definition.Slug, rows[0].Part.Day)
}

// withZeros is parts, one range's parts of an eval in day order, with each of zeros (cutZeros) on
// each day that holds a part and no part of the zero's series, set on that day, after the day's
// parts: parts itself where zeros adds none. The zero parts share their samples and counts, which
// no fold writes.
func withZeros(parts, zeros []measures.DayPart) []measures.DayPart {
	if len(zeros) == 0 || len(parts) == 0 {
		return parts
	}
	index := make(map[string]int, len(zeros))
	for at, zero := range zeros {
		index[zero.Series] = at
	}
	held := make([]bool, len(zeros))
	// mark sets in held each of zeros whose series the day of parts[from] holds a part of, and
	// answers the end of that day's parts.
	mark := func(from int) int {
		clear(held)
		to := dayEnd(parts, from)
		for _, part := range parts[from:to] {
			if at, found := index[part.Series]; found {
				held[at] = true
			}
		}
		return to
	}
	added := 0
	for from := 0; from < len(parts); {
		from = mark(from)
		for _, marked := range held {
			if !marked {
				added++
			}
		}
	}
	if added == 0 {
		return parts
	}
	filled := make([]measures.DayPart, 0, len(parts)+added)
	for from := 0; from < len(parts); {
		to := mark(from)
		filled = append(filled, parts[from:to]...)
		for at, zero := range zeros {
			if !held[at] {
				zero.Day = parts[from].Day
				filled = append(filled, zero)
			}
		}
		from = to
	}
	return filled
}

// dayEnd is the end of the run of parts, in day order, that holds the day of parts[from].
func dayEnd(parts []measures.DayPart, from int) int {
	to := from + 1
	for to < len(parts) && parts[to].Day.Equal(parts[from].Day) {
		to++
	}
	return to
}

// valuesOf is each of listed, definition's eval's listed series, with its values: windowed and
// compared, the folds of the window's rows and the compare range's (nil with no compare range),
// via, the via-repository counts of the window's rows, and daily and compareDaily, the window's and
// the compare range's days that hold a row of the eval, each in day order, which the per-day
// arrays of each series days answers them of hold (answersDays); read against firsts, each series'
// first day, as SeriesValuesOf says. It is the statement both reads make of their folds,
// SeriesValuesOf's of the day rows and StoredFigures.SeriesValues' of the stored figures.
func valuesOf(definition Definition, listed []Series, windowed map[string]Statistics, via map[string]int, compared map[string]Statistics,
	daily, compareDaily []dayFold, firsts map[string]time.Time, window Range, compare *Range, days Days) []SeriesValues {
	values := make([]SeriesValues, len(listed))
	for index, series := range listed {
		first, held := firsts[series.Series]
		value := SeriesValues{Series: series, Window: windowed[series.Series], ViaRepository: via[series.Series], Days: []DayPoint{}}
		if held {
			value.DataSince = new(first.Format(time.DateOnly))
		}
		if !held || window.From.Before(first) {
			value.Window = noData(value.Window)
		}
		if compare != nil {
			value.Compare = compared[series.Series]
			if !held || compare.From.Before(first) {
				value.Compare = noData(value.Compare)
			}
			value.Change = changeOf(value.Window, value.Compare)
			value.CompareDays = []DayPoint{}
		}
		if answersDays(definition, series, days) {
			value.Days = dayPoints(value.Days, series.Series, daily)
			if compare != nil {
				value.CompareDays = dayPoints(value.CompareDays, series.Series, compareDaily)
			}
		}
		values[index] = value
	}
	return values
}

// Apply is values, the listed series of entry with their values as SeriesValuesOf or
// StoredFigures.SeriesValues states them over window and compare (nil for none), with the value of
// each `last` series s holds (StepLastIn) stated from s in place of the day rows' fold, changed in
// place: the window's `value` is the value of the newest reading at the window's end, and the
// compare range's the newest at its end, and the change between them follows. The value is the
// reading's whatever the range's day rows hold, since a step line holds each value until the next
// reading; it is null where that reading has no value, which ends the line, or where the range
// ends before any reading. A range that starts before the series' first day (firsts, FirstDaysIn)
// still reads no data, as valuesOf states it (R18). Every other statistic, and every other series,
// stands as the day rows state it: a `last` series no step chart draws states no value for a range
// with no reading (valuesOf, noData).
func (s StepLast) Apply(entry Entry, values []SeriesValues, firsts map[string]time.Time, window Range, compare *Range) []SeriesValues {
	for index := range values {
		value := &values[index]
		ends, held := s[stepSeries{evalID: entry.Definition.EvalID, series: value.Series.Series}]
		if !held {
			continue
		}
		first, begun := firsts[value.Series.Series]
		if begun && !window.From.Before(first) {
			value.Window = withValue(value.Window, ends.window)
		}
		if compare != nil {
			if begun && !compare.From.Before(first) {
				value.Compare = withValue(value.Compare, ends.compare)
			}
			value.Change = changeOf(value.Window, value.Compare)
		}
	}
	return values
}

// withValue is stats with its `value` the figure given, as a copy, so no other read's statistics
// change with it.
func withValue(stats Statistics, figure *float64) Statistics {
	stated := maps.Clone(stats)
	if stated == nil {
		stated = Statistics{}
	}
	stated["value"] = figure
	return stated
}

// dayPoints is points with each day of daily that holds a fold of series appended, in daily's
// order: one range's per-day array of a headline series.
func dayPoints(points []DayPoint, series string, daily []dayFold) []DayPoint {
	for _, day := range daily {
		if stats, found := day.folded[series]; found {
			points = append(points, DayPoint{Day: day.day.Format(time.DateOnly), Statistics: stats})
		}
	}
	return points
}

// noData is stats with every statistic null: a range the series has no data for.
func noData(stats Statistics) Statistics {
	return blank(slices.Collect(maps.Keys(stats))...)
}

// changeOf is each statistic of window less compare's, null where either has no value, or where
// the difference of two finite figures is past what a float holds, which no answer can write.
func changeOf(window, compare Statistics) Statistics {
	change := make(Statistics, len(window))
	for name, value := range window {
		change[name] = nil
		if against := compare[name]; value != nil && against != nil {
			if difference := *value - *against; !math.IsInf(difference, 0) {
				change[name] = &difference
			}
		}
	}
	return change
}

// Withhold is values, the listed series of definition's eval with their values over window and
// compare (nil for none) as SeriesValuesOf or StoredFigures.SeriesValues states them, under b's
// rule (Built), changed in place: a range that holds a day before b's today that the stored rows
// of the eval's family are not whole through answers no value, every statistic null as a range
// that starts before its series' first day answers, and the change from the compare range with it;
// each day's own value (the per-day array), data_since and the via-repository count stand. Today is
// none of those days: at each UTC midnight the pass the midnight starts writes the new day's rows,
// and a read in the moments before it answers the days before it. An eval no walk builds the rows
// of (builtWalk) is answered as it is. Every read that states an eval's values over a range states
// them through it, whether from the day rows or from the stored figures: the list read, the one
// eval's read, the read across projects and the evals live view (api's evalValues.items).
func (b Built) Withhold(definition Definition, values []SeriesValues, window Range, compare *Range) []SeriesValues {
	key, walked := builtWalk(definition)
	if !walked {
		return values
	}
	windowed, compared := b.unbuilt(key, window), compare != nil && b.unbuilt(key, *compare)
	if !windowed && !compared {
		return values
	}
	for index := range values {
		value := &values[index]
		if windowed {
			value.Window = noData(value.Window)
		}
		if compare != nil {
			if compared {
				value.Compare = noData(value.Compare)
			}
			value.Change = changeOf(value.Window, value.Compare)
		}
	}
	return values
}

// WindowStatistics is each of series' statistics over the window, by series name: what the eval's
// verdict judges (VerdictOf).
func WindowStatistics(series []SeriesValues) map[string]Statistics {
	window := make(map[string]Statistics, len(series))
	for _, one := range series {
		window[one.Series.Series] = one.Window
	}
	return window
}

// HeadlineStatistic is the statistic series, one of definition's, is stated by where nothing
// names one: the figure its fold leads with. A computed eval's source names its own
// (computedSources), since each fold states statistics of its own, which its series' agg need
// not name (deploy-frequency's `deploys` sums its days and states per_day, deploys, with_prs and
// with_prs_per_day, no `sum`); a logged series' agg names it. An eval's target with no judges
// judges its primary series' headline statistic.
func HeadlineStatistic(definition Definition, series Series) string {
	if definition.Computed() {
		if source, held := computedSources[definition.Source]; held {
			base, _ := metrics.SplitCutSeries(series.Series)
			return source.headline(base)
		}
	}
	switch series.Agg {
	case AggSum:
		return "sum"
	case AggRatio:
		return "rate"
	case AggQuantile:
		return "median"
	case AggMax:
		return "max"
	case AggWeightedMean:
		return "mean"
	}
	return "value"
}

// stated is the headline of a fold that leads every series with one statistic.
func stated(statistic string) func(string) string {
	return func(string) string { return statistic }
}

// oneSeries is the fold of an eval stated by one series alone: each other name answers no figure.
func oneSeries(series string, fold func(parts []measures.DayPart, days Range) Statistics) seriesFold {
	return func(parts []measures.DayPart, days Range, names []string) map[string]Statistics {
		folded := make(map[string]Statistics, len(names))
		for _, name := range names {
			folded[name] = Statistics{}
			if name == series {
				folded[name] = fold(parts, days)
			}
		}
		return folded
	}
}

// byCut is the fold of a Legion eval, whose every series is stored in its cuts (metrics.CutSeries):
// fold runs once per cut the names hold, and read states one series, by its name before the cut,
// from that cut's fold.
func byCut[F any](fold func([]measures.DayPart, metrics.Scope) F, read func(F, string) Statistics) seriesFold {
	return func(parts []measures.DayPart, _ Range, names []string) map[string]Statistics {
		cuts := map[metrics.Scope]F{}
		folded := make(map[string]Statistics, len(names))
		for _, name := range names {
			base, cut := metrics.SplitCutSeries(name)
			answer, done := cuts[cut]
			if !done {
				answer = fold(parts, cut)
				cuts[cut] = answer
			}
			folded[name] = read(answer, base)
		}
		return folded
	}
}

// blank is a Statistics naming each of names with no figure.
func blank(names ...string) Statistics {
	stats := make(Statistics, len(names))
	for _, name := range names {
		stats[name] = nil
	}
	return stats
}

// holds reports whether parts hold a part of series: a fold over none reads "no data".
func holds(parts []measures.DayPart, series string) bool {
	return slices.ContainsFunc(parts, func(part measures.DayPart) bool { return part.Series == series })
}

// deploy-frequency's `deploys` (measures.FoldDeployFrequency): per_day, deploys, with_prs,
// with_prs_per_day.
func deployFrequencyStatistics(parts []measures.DayPart, days Range) Statistics {
	return deployFrequencyOf(measures.FoldDeployFrequency(parts, measures.Window{From: days.From, To: days.To}))
}

// deployFrequencyOf is deploy-frequency's `deploys` statistics of a folded deploy frequency, every
// figure nil where folded is (no part).
func deployFrequencyOf(folded *measures.DeployFrequency) Statistics {
	stats := blank("per_day", "deploys", "with_prs", "with_prs_per_day")
	if folded != nil {
		stats["per_day"], stats["deploys"] = new(folded.PerDay), new(float64(folded.SuccessfulDeploys))
		stats["with_prs"], stats["with_prs_per_day"] = new(float64(folded.DeploysWithPRs)), new(folded.WithPRsPerDay)
	}
	return stats
}

// deploy-run-success's `runs` (measures.FoldDeployRunSuccess): rate, concluded,
// reached_production, cancelled.
func deployRunSuccessStatistics(parts []measures.DayPart, _ Range) Statistics {
	return deployRunSuccessOf(measures.FoldDeployRunSuccess(parts))
}

// deployRunSuccessOf is deploy-run-success's `runs` statistics of a folded run success, every
// figure nil where folded is (no part).
func deployRunSuccessOf(folded *measures.DeployRunSuccess) Statistics {
	stats := blank("rate", "concluded", "reached_production", "cancelled")
	if folded != nil {
		stats["rate"], stats["concluded"] = folded.Rate, new(float64(folded.Concluded))
		stats["reached_production"], stats["cancelled"] = new(float64(folded.ReachedProduction)), new(float64(folded.Cancelled))
	}
	return stats
}

// A lead time's `minutes` (measures.FoldLeadTime): n, median, p90, max.
func leadTimeStatistics(parts []measures.DayPart, _ Range) Statistics {
	if !holds(parts, measures.SeriesMinutes) {
		return blank("n", "median", "p90", "max")
	}
	return LeadTimeStatistics(measures.FoldLeadTime(parts))
}

// LeadTimeStatistics is a lead time eval's `minutes` statistics of a folded lead time (n, median,
// p90, max): what merge-to-production and pr-open-to-merge state of the cell the Pipeline's two
// lead-time cards fold, which those cards are judged by (VerdictOf).
func LeadTimeStatistics(cell measures.LeadTimeCell) Statistics {
	return Statistics{"n": new(float64(cell.N)), "median": cell.MedianMinutes, "p90": cell.P90Minutes, "max": cell.MaxMinutes}
}

// rework-share's `prs` (measures.FoldReworkShare): rate.
func reworkShareStatistics(parts []measures.DayPart, _ Range) Statistics {
	return Statistics{"rate": measures.FoldReworkShare(parts)}
}

// change-fail-rate's `per_deploy` (measures.FoldChangeFailRate): rate, failed (the deploys with a
// counted failure) and total (every deploy).
func changeFailRateStatistics(parts []measures.DayPart, _ Range) Statistics {
	return changeFailRateOf(measures.FoldChangeFailRate(parts))
}

// changeFailRateOf is change-fail-rate's `per_deploy` statistics of a folded change fail rate,
// every figure nil where folded is (no part was folded: "no data").
func changeFailRateOf(folded *measures.ChangeFailRate) Statistics {
	stats := blank("rate", "failed", "total")
	if folded != nil {
		stats["rate"], stats["failed"], stats["total"] = folded.Rate, new(float64(folded.Failed)), new(float64(folded.Total))
	}
	return stats
}

// failed-deploy-recovery's `minutes` (measures.FoldRecovery): n (the restores timed), median and
// not_restored, every figure nil where no part was folded, and the median nil where no failure was
// restored.
func recoveryStatistics(parts []measures.DayPart, _ Range) Statistics {
	stats := blank("n", "median", "not_restored")
	if folded := measures.FoldRecovery(parts); folded != nil {
		stats["n"], stats["median"], stats["not_restored"] = new(float64(folded.N)), folded.MedianMinutes, new(float64(folded.NotRestored))
	}
	return stats
}

// deployment-rework-rate's `deploys` (measures.FoldReworkRate): rate, restoring (the deploys that
// restored a counted failure) and total (every deploy), every figure nil where no part was folded.
func reworkRateStatistics(parts []measures.DayPart, _ Range) Statistics {
	stats := blank("rate", "restoring", "total")
	if folded := measures.FoldReworkRate(parts); folded != nil {
		stats["rate"], stats["restoring"], stats["total"] = folded.Rate, new(float64(folded.Restoring)), new(float64(folded.Total))
	}
	return stats
}

// A CI eval's `minutes` (measures.FoldTiming): n, median, p90, success, failure, cancelled,
// success_rate.
func timingStatistics(parts []measures.DayPart, _ Range) Statistics {
	stats := blank("n", "median", "p90", "success", "failure", "cancelled", "success_rate")
	if holds(parts, measures.SeriesMinutes) {
		cell := measures.FoldTiming(parts)
		stats["n"], stats["median"], stats["p90"] = new(float64(cell.N)), cell.MedianMinutes, cell.P90Minutes
		stats["success"], stats["failure"], stats["cancelled"] = new(float64(cell.Success)), new(float64(cell.Failure)), new(float64(cell.Cancelled))
		stats["success_rate"] = cell.SuccessRate
	}
	return stats
}

// sampleStatistics is a sample series of a Legion fold (metrics.SampleFold): n, median and p90,
// and sum under sumName where the series states its sum ("" for none).
func sampleStatistics(fold *metrics.SampleFold, sumName string) Statistics {
	stats := blank("n", "median", "p90")
	if sumName != "" {
		stats[sumName] = nil
	}
	if fold != nil {
		stats["n"], stats["median"], stats["p90"] = new(float64(fold.N)), fold.Median, fold.P90
		if sumName != "" {
			stats[sumName] = new(fold.Sum)
		}
	}
	return stats
}

// legion-work-time's `hours` (metrics.FoldWorkTime): n, median, p90.
func workTimeStatistics(fold *metrics.SampleFold, base string) Statistics {
	if base != metrics.SeriesHours {
		return Statistics{}
	}
	return sampleStatistics(fold, "")
}

// legion-slot-wait's `hours` (metrics.FoldSlotWait): hours (the sum), n, median, p90.
func slotWaitStatistics(fold *metrics.SampleFold, base string) Statistics {
	if base != metrics.SeriesHours {
		return Statistics{}
	}
	return sampleStatistics(fold, "hours")
}

// legion-idle-time's `<role>` (metrics.FoldIdleTime): hours (the sum), n, median, p90.
func idleTimeStatistics(fold map[string]metrics.SampleFold, role string) Statistics {
	if held, found := fold[role]; found {
		return sampleStatistics(&held, "hours")
	}
	return sampleStatistics(nil, "hours")
}

// legion-phase-time's `<role>` (metrics.FoldPhaseTime): one bar's n, issues, hours,
// median_per_issue and five segments, and idle_share, its cut's idle hours over its hours, which
// every bar of the cut states so a judge can name it on any.
func phaseTimeStatistics(fold *metrics.PhaseTimeFold, role string) Statistics {
	stats := blank("n", "issues", "hours", "median_per_issue", "idle_share")
	for segment := range (metrics.Segments{}).ByName() {
		stats[string(segment)] = nil
	}
	if fold == nil {
		return stats
	}
	stats["idle_share"] = fold.IdleShare
	bar, found := fold.Bars[role]
	if !found {
		return stats
	}
	stats["n"], stats["issues"], stats["hours"], stats["median_per_issue"] = new(float64(bar.N)), new(float64(bar.Issues)), new(bar.Hours), bar.MedianPerIssue
	for segment, hours := range bar.Segments.ByName() {
		stats[string(segment)] = new(hours)
	}
	return stats
}

// legion-rework's three series (metrics.FoldRework): `review_rounds` (n, median, p90),
// `sent_back` (sent_back the numerator, n the denominator, share) and `hours_after_first_review`
// (hours the sum, n, median, p90).
func reworkStatistics(fold *metrics.ReworkFold, base string) Statistics {
	if fold == nil {
		fold = &metrics.ReworkFold{}
	}
	switch base {
	case metrics.SeriesReviewRounds:
		return sampleStatistics(fold.ReviewRounds, "")
	case metrics.SeriesHoursAfterFirstReview:
		return sampleStatistics(fold.HoursAfterFirstReview, "hours")
	case metrics.SeriesSentBack:
		stats := blank("sent_back", "n", "share")
		if fold.SentBack != nil {
			stats["sent_back"], stats["n"], stats["share"] = new(float64(fold.SentBack.Num)), new(float64(fold.SentBack.Den)), fold.SentBack.Share
		}
		return stats
	}
	return Statistics{}
}

// legion-splitting's series (metrics.FoldSplitting): each `filed:<class>` and `finished`, issues;
// `roots`, issues (the finished roots), children and children_per_root; and
// `hours_with_children` and `hours_without_children`, n, median and p90.
func splittingStatistics(fold *metrics.SplittingFold, base string) Statistics {
	if class, filed := strings.CutPrefix(base, metrics.FilingSeriesPrefix); filed {
		stats := blank("issues")
		if fold != nil {
			stats["issues"] = new(float64(fold.Filed[class]))
		}
		return stats
	}
	var roots *metrics.RootsFold
	if fold != nil {
		roots = fold.Roots
	}
	switch base {
	case metrics.SeriesFinished:
		stats := blank("issues")
		if fold != nil {
			stats["issues"] = new(float64(fold.Finished))
		}
		return stats
	case metrics.SeriesRoots:
		stats := blank("issues", "children", "children_per_root")
		if roots != nil {
			stats["issues"], stats["children"], stats["children_per_root"] = new(float64(roots.FinishedRoots)), new(float64(roots.Children)), roots.ChildrenPerRoot
		}
		return stats
	case metrics.SeriesHoursWithChildren, metrics.SeriesHoursWithoutChildren:
		var samples *metrics.SampleFold
		if roots != nil {
			samples = roots.HoursWithoutChildren
			if base == metrics.SeriesHoursWithChildren {
				samples = roots.HoursWithChildren
			}
		}
		return sampleStatistics(samples, "")
	}
	return Statistics{}
}

// codeFold is the fold of a code eval (code_days.go): each group series `<base>:<group>` of one of
// bases folded by groupFold (fold.FoldSurvival or fold.FoldRework, codeGroupStatistics), the status
// series by fold.FoldStatus over days (codeStatusStatistics), and any other name no figure.
func codeFold(groupFold func([]measures.DayPart, string) fold.GroupFigures, bases ...string) seriesFold {
	return func(parts []measures.DayPart, days Range, names []string) map[string]Statistics {
		folded := make(map[string]Statistics, len(names))
		for _, name := range names {
			base, _, grouped := strings.Cut(name, ":")
			switch {
			case name == fold.SeriesStatus:
				folded[name] = codeStatusStatistics(fold.FoldStatus(parts, days.From, days.To))
			case grouped && slices.Contains(bases, base):
				folded[name] = codeGroupStatistics(groupFold(parts, name))
			default:
				folded[name] = Statistics{}
			}
		}
		return folded
	}
}

// codeHeadline is a code eval's headline: measured_days of the status series, and share of every
// group series.
func codeHeadline(series string) string {
	if series == fold.SeriesStatus {
		return "measured_days"
	}
	return "share"
}

// A code eval's group series (fold.GroupFigures): share, lines (the lines alive at their marks, or
// removed in the series' kind), added (the lines the group's changes added), changes, and
// via_repository (those of them with no issue), each nil where the window reads "no data".
func codeGroupStatistics(figures fold.GroupFigures) Statistics {
	return Statistics{"share": figures.Share, "lines": figures.Lines, "added": figures.Added, "changes": figures.Changes,
		"via_repository": figures.ViaRepository}
}

// A code eval's `status` (fold.Status): measured_days, marked_days, blocked_days, blocked_files
// (the files GitHub listed with changes and no whole patch, summed over the blocked days, so a
// commit whose listing may not hold the whole commit blocks its days and adds only the files it
// listed with no whole patch), first_marked_day (the oldest marked day's UTC midnight in Unix
// seconds, nil with none), groups (the groups the rows were built under, nil with no row),
// repo_unreadable (the rows naming a repository the App cannot read) and waiting_days (the days of
// the range after its newest row).
func codeStatusStatistics(status fold.Status) Statistics {
	stats := Statistics{
		"measured_days": new(float64(status.MeasuredDays)), "marked_days": new(float64(status.MarkedDays)),
		"blocked_days": new(float64(status.BlockedDays)), "blocked_files": new(float64(status.BlockedFiles)),
		"first_marked_day": nil, "groups": nil,
		"repo_unreadable": new(float64(status.RepoUnreadable)), "waiting_days": new(float64(status.WaitingDays)),
	}
	if status.FirstMarkedDay != nil {
		stats["first_marked_day"] = new(float64(status.FirstMarkedDay.Unix()))
	}
	if status.Groups != nil {
		stats["groups"] = new(float64(*status.Groups))
	}
	return stats
}

// readsSamples reports whether the fold of series, one of definition's eval, reads its day rows'
// sample lists, so a window read sends them only where it does (DayWindowIn). A computed eval's fold
// reads what its builders store, and they store a sample list only for a series whose fold merges
// one; a logged series' agg reads them for a quantile alone (aggStatistics), though the readings
// write keeps every value whatever the agg, so a later change of agg still folds every day.
func readsSamples(definition Definition, series Series) bool {
	return definition.Computed() || series.Agg == AggQuantile
}

// aggStatistics is a logged series folded by its agg over the parts of series among parts, every
// figure nil where they hold none:
//
//   - sum: sum, n;
//   - ratio: rate, the summed weighted values over the summed weights (a reading's value weighted
//     by its n, or 1), n;
//   - weighted_mean: mean, the same quotient, n;
//   - quantile: n, sum, median, p90 and max, over the merge of the days' samples
//     (measures.Quantile);
//   - max: max, n;
//   - last: value, the last value of the part measured last, n. Of parts whose last values were
//     measured at one moment (two repositories' rows of one day, in a read of repositories) it is
//     the one written later (lastBefore: the write that began later, then the later reading of
//     one write), the order a logged eval's row of the whole project breaks the same tie by
//     (addParts), whatever order the parts come in.
func aggStatistics(agg string, parts []measures.DayPart, series string) Statistics {
	var stats Statistics
	switch agg {
	case AggSum:
		stats = blank("sum", "n")
	case AggRatio:
		stats = blank("rate", "n")
	case AggWeightedMean:
		stats = blank("mean", "n")
	case AggQuantile:
		stats = blank("n", "sum", "median", "p90", "max")
	case AggMax:
		stats = blank("max", "n")
	default:
		stats = blank("value", "n")
	}
	folded := measures.FoldSeries(parts, series)
	if folded.Parts == 0 {
		return stats
	}
	var n int
	var largest *float64
	// last is the part of the reading that holds the last value, held once a part holds one.
	var last dayPart
	held := false
	for _, part := range parts {
		if part.Series != series {
			continue
		}
		n += part.N
		if part.Max != nil && (largest == nil || *part.Max > *largest) {
			largest = part.Max
		}
		if candidate, ok := lastOf(part); ok && (!held || last.lastBefore(candidate)) {
			last, held = candidate, true
		}
	}
	stats["n"] = new(float64(n))
	switch agg {
	case AggSum:
		stats["sum"] = new(folded.Sum)
	case AggRatio, AggWeightedMean:
		name := "rate"
		if agg == AggWeightedMean {
			name = "mean"
		}
		if folded.Den != 0 {
			stats[name] = new(folded.Num / folded.Den)
		}
	case AggQuantile:
		stats["sum"], stats["max"] = new(folded.Sum), largest
		if samples := measures.MergedSamples(parts, series); samples.Len() > 0 {
			stats["median"], stats["p90"] = new(samples.Quantile(0.5)), new(samples.Quantile(0.9))
		}
	case AggMax:
		stats["max"] = largest
	default:
		if held {
			stats["value"] = new(last.value)
		}
	}
	return stats
}
