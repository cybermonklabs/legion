package evals

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dayparts"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// An eval read states each listed series' statistics for a range of days: the figures a card
// shows and a target judges, a judge naming one as `<series>.<stat>`. They are folded from the
// stored day rows of the range (DayWindowIn), never from the population again (R12):
//
//   - a computed eval through the one fold its source names (computedSources), a fold of the
//     measures or metrics package, which the delivery routes answer through too (R7), so one rule
//     has one statement;
//   - a logged eval through each series' own fold, its agg (aggStatistics), since no function
//     computes it.

// Statistics is one series' figures over one range, by name. A figure the range holds no value of
// is nil: "no data", never 0.
type Statistics map[string]*float64

// seriesFold folds an eval's day parts of one range into the statistics of each of series, by
// series name; days is the range, whole UTC days, which a per-day figure divides by. A series the
// fold has no figure of answers an empty Statistics.
type seriesFold func(*Store, []dayparts.Part, Range, []string) map[string]Statistics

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
	SourceFoldDeployFrequency:   {oneSeries(func(s *Store) string { return s.metadata.SeriesDeploys }, (*Store).deployFrequencyStatistics), stated("per_day")},
	SourceFoldDeployRunSuccess:  {oneSeries(func(s *Store) string { return s.metadata.SeriesRuns }, (*Store).deployRunSuccessStatistics), stated("rate")},
	SourceFoldLeadTime:          {oneSeries(func(s *Store) string { return s.metadata.SeriesMinutes }, (*Store).leadTimeStatistics), stated("median")},
	SourceFoldReworkShare:       {oneSeries(func(s *Store) string { return s.metadata.SeriesPRs }, (*Store).reworkShareStatistics), stated("rate")},
	SourceFoldChangeFailureRate: {(*Store).changeFailureRateStatistics, stated("rate")},
	SourceFoldTimeToRestore:     {oneSeries(func(s *Store) string { return s.metadata.SeriesMinutes }, (*Store).timeToRestoreStatistics), stated("median")},
	SourceFoldTiming:            {oneSeries(func(s *Store) string { return s.metadata.SeriesMinutes }, (*Store).timingStatistics), stated("median")},
	// unowned-p0's day rows are the counts at the day's last write, the project's and each
	// repository's (WriteUnownedP0Day); a window reads its newest day's, the sum of that day's rows.
	SourceListUnownedP0: {oneSeries(func(*Store) string { return SeriesUnownedP0 }, func(_ *Store, parts []dayparts.Part, days Range) Statistics { return unownedP0Statistics(parts, days) }), stated("value")},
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
}

// FoldStatistics is the statistics of each of series over parts, the day parts of one range of
// days of definition's eval (those of other evals are passed over): by the fold definition's
// source names for a computed eval, by each series' agg for a logged one. A computed eval whose
// source names no fold of this package (one an older build's catalogue seeded, under a source this
// build no longer holds) answers no figure. A figure the fold leaves outside what a float holds
// has no value: each day row holds finite parts (the readings write refuses a row that would not,
// CodeReadingDayOverflow), but the parts of a range of days can still sum past the largest float,
// and no read could answer that figure.
func (s *Store) FoldStatistics(definition Definition, series []Series, parts []dayparts.Part, days Range) map[string]Statistics {
	var folded map[string]Statistics
	source, held := computedSources[definition.Source]
	switch {
	case definition.Computed() && held:
		names := make([]string, len(series))
		for index, one := range series {
			names[index] = one.Series
		}
		folded = source.fold(s, parts, days, names)
	case definition.Computed():
		folded = make(map[string]Statistics, len(series))
		for _, one := range series {
			folded[one.Series] = Statistics{}
		}
	default:
		folded = make(map[string]Statistics, len(series))
		for _, one := range series {
			folded[one.Series] = aggStatistics(one.Agg, parts, one.Series)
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
// project through a repository rather than an issue; and days, the window's per-day array of a
// headline series ([] for a control series): one point per day that holds a part of it, a
// repository cut's zero part of it among them (cutZeros).
type SeriesValues struct {
	Series
	Window        Statistics `json:"window"`
	Compare       Statistics `json:"compare"`
	Change        Statistics `json:"change"`
	DataSince     *string    `json:"data_since"`
	ViaRepository int        `json:"via_repository"`
	Days          []DayPoint `json:"days"`
}

// DayPoint is one day of a headline series' per-day array: the day (YYYY-MM-DD, UTC) and the
// series' statistics over that day's rows alone, through the same fold as the window's.
type DayPoint struct {
	Day        string     `json:"day"`
	Statistics Statistics `json:"statistics"`
}

// listedAndHeadline is entry's listed series, and those of them that are headline series, in
// entry's order: the series SeriesValuesOf folds over a range, and those it folds over each day
// of the window (foldDay).
func listedAndHeadline(entry Entry) (listed, headline []Series) {
	for _, series := range entry.Series {
		if !series.Listed {
			continue
		}
		listed = append(listed, series)
		if series.Role == RoleHeadline {
			headline = append(headline, series)
		}
	}
	return listed, headline
}

// SeriesValuesOf is each listed series of entry with its values over rows, the eval's day rows of
// window and of compare, the compare range, nil for none (DayWindowIn), and firsts, each series'
// first day (FirstDaysIn). A range that starts before a series' first day, or a series with no first
// day at all, reads "no data": every statistic of that range null, whatever rows the range holds;
// the per-day array still answers each day that holds a row (R12). In a repository's cut, each day
// that holds a row of the eval also folds the zero part of each series of it the day holds no row
// of (cutZeros, withZeros): in the window, in the compare range and in the day's own fold.
//
// It folds the rows in the one order every fold of them takes (sortWindowRows), which it sorts rows
// into in place, so a fold whose sums depend on the order of its parts answers the same bits
// whatever order the read's plan answered its rows in.
func (s *Store) SeriesValuesOf(entry Entry, rows []WindowRow, firsts map[string]time.Time, window Range, compare *Range) []SeriesValues {
	listed, headline := listedAndHeadline(entry)
	sortWindowRows(rows)
	var windowParts, compareParts []dayparts.Part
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
	windowed := s.FoldStatistics(definition, listed, windowParts, window)
	var compared map[string]Statistics
	if compare != nil {
		compared = s.FoldStatistics(definition, listed, compareParts, *compare)
	}
	// Each day of the window folded alone, by the same fold, for the headline series' arrays: the
	// window's parts are in day order, so each day's are one run of them.
	var daily []dayFold
	for from := 0; from < len(windowParts); {
		to := dayEnd(windowParts, from)
		day := windowParts[from].Day
		daily = append(daily, dayFold{day: day, folded: s.foldDay(definition, headline, windowParts[from:to], day)})
		from = to
	}
	return valuesOf(listed, windowed, via, compared, daily, firsts, window, compare)
}

// sortWindowRows sorts rows in place into the one order a read of the day rows folds them in
// (SeriesValuesOf): by day, and within a day by the key each row is stored under (WindowRow.owner),
// then by its repository (WindowRow.repo) and then by its series. A day of one series can hold
// several rows: a project's own row and an owner key's (owners.go), and in the cut of the project's
// default repository its own row of the repository and its own row stored under
// legionfacts.DefaultRepo (repoCut). No two rows of one eval and range share all four, so the order
// is total, and a sum of floats, whose bits depend on the order of its parts (1e16, -1e16 and 1 sum
// to 1 in that order and to 0 in another), answers the same bits whatever order the database
// answered the rows in.
func sortWindowRows(rows []WindowRow) {
	slices.SortFunc(rows, func(a, b WindowRow) int {
		if order := a.Part.Day.Compare(b.Part.Day); order != 0 {
			return order
		}
		return cmp.Or(strings.Compare(a.owner, b.owner), strings.Compare(a.repo, b.repo), strings.Compare(a.Part.Series, b.Part.Series))
	})
}

// foldDay is the fold of parts, one day's parts of definition's eval (a repository cut's zero parts
// among them, withZeros), of each of headline, its headline series, that holds a part that day,
// over that day alone: a day of a headline series' per-day array, which a read of the day rows
// answers through it (SeriesValuesOf). With no headline series it is empty.
func (s *Store) foldDay(definition Definition, headline []Series, parts []dayparts.Part, day time.Time) map[string]Statistics {
	kept := map[string]Statistics{}
	if len(headline) == 0 {
		return kept
	}
	folded := s.FoldStatistics(definition, headline, parts, Range{From: day, To: day.AddDate(0, 0, 1)})
	for _, series := range headline {
		if holds(parts, series.Series) {
			kept[series.Series] = folded[series.Series]
		}
	}
	return kept
}

// dayFold is one day of a window that holds a row of the eval: the fold of that day's parts alone
// of each headline series that holds a part that day (foldDay).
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
func cutZeros(definition Definition, rows []WindowRow) []dayparts.Part {
	if len(rows) == 0 || rows[0].repo == "" || !definition.Computed() {
		return nil
	}
	return zeroLegionParts(definition.Slug, rows[0].Part.Day)
}

// withZeros is parts, one range's parts of an eval in day order, with each of zeros (cutZeros) on
// each day that holds a part and no part of the zero's series, set on that day, after the day's
// parts: parts itself where zeros adds none. The zero parts share their samples and counts, which
// no fold writes.
func withZeros(parts, zeros []dayparts.Part) []dayparts.Part {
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
	filled := make([]dayparts.Part, 0, len(parts)+added)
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
func dayEnd(parts []dayparts.Part, from int) int {
	to := from + 1
	for to < len(parts) && parts[to].Day.Equal(parts[from].Day) {
		to++
	}
	return to
}

// valuesOf is each of listed, an eval's listed series, with its values: windowed and compared, the
// folds of the window's rows and the compare range's (nil with no compare range), via, the
// via-repository counts of the window's rows, and daily, the window's days that hold a row of the
// eval, in day order; read against firsts, each series' first day, as SeriesValuesOf says. It is
// the statement SeriesValuesOf makes of its folds.
func valuesOf(listed []Series, windowed map[string]Statistics, via map[string]int, compared map[string]Statistics, daily []dayFold,
	firsts map[string]time.Time, window Range, compare *Range) []SeriesValues {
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
		}
		if series.Role == RoleHeadline {
			for _, day := range daily {
				if stats, found := day.folded[series.Series]; found {
					value.Days = append(value.Days, DayPoint{Day: day.day.Format(time.DateOnly), Statistics: stats})
				}
			}
		}
		values[index] = value
	}
	return values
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
// compare (nil for none) as SeriesValuesOf states them, under b's rule (Built), changed in place: a
// range that holds a day before b's today that the stored rows of the eval's family are not whole
// through answers no value, every statistic null as a range that starts before its series' first
// day answers, and the change from the compare range with it; each day's own value (the per-day
// array), data_since and the via-repository count stand. Today is none of those days (unbuilt). An
// eval no family's record covers (builtWalk) is answered as it is. A read that states an eval's
// values over a range from its day rows states them through it.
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
func oneSeries(series func(*Store) string, fold func(*Store, []dayparts.Part, Range) Statistics) seriesFold {
	return func(s *Store, parts []dayparts.Part, days Range, names []string) map[string]Statistics {
		folded := make(map[string]Statistics, len(names))
		expected := series(s)
		for _, name := range names {
			folded[name] = Statistics{}
			if name == expected {
				folded[name] = fold(s, parts, days)
			}
		}
		return folded
	}
}

// byCut is the fold of a Legion eval, whose every series is stored in its cuts (metrics.CutSeries):
// fold runs once per cut the names hold, and read states one series, by its name before the cut,
// from that cut's fold.
func byCut[F any](fold func([]dayparts.Part, metrics.Scope) F, read func(F, string) Statistics) seriesFold {
	return func(_ *Store, parts []dayparts.Part, _ Range, names []string) map[string]Statistics {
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
func holds(parts []dayparts.Part, series string) bool {
	return slices.ContainsFunc(parts, func(part dayparts.Part) bool { return part.Series == series })
}

func (s *Store) deployFrequencyStatistics(parts []dayparts.Part, days Range) Statistics {
	return s.delivery.DeployFrequency(parts, days.From, days.To)
}

func (s *Store) deployRunSuccessStatistics(parts []dayparts.Part, _ Range) Statistics {
	return s.delivery.DeployRunSuccess(parts)
}

func (s *Store) leadTimeStatistics(parts []dayparts.Part, _ Range) Statistics {
	return s.delivery.LeadTime(parts)
}

func LeadTimeStatistics(cell ports.LeadTime) Statistics {
	return cell.Statistics()
}

func (s *Store) reworkShareStatistics(parts []dayparts.Part, _ Range) Statistics {
	return s.delivery.ReworkShare(parts)
}

func (s *Store) changeFailureRateStatistics(parts []dayparts.Part, _ Range, names []string) map[string]Statistics {
	shares := s.changeFailureRateOf(s.delivery.ChangeFailureRate(parts))
	folded := make(map[string]Statistics, len(names))
	for _, name := range names {
		folded[name] = shares[name]
		if folded[name] == nil {
			folded[name] = Statistics{}
		}
	}
	return folded
}

func (s *Store) changeFailureRateOf(perDeploy, perPR, upperBound map[string]*float64) map[string]Statistics {
	return map[string]Statistics{s.metadata.SeriesPerDeploy: perDeploy, s.metadata.SeriesPerPR: perPR, s.metadata.SeriesUpperBound: upperBound}
}

func (s *Store) timeToRestoreStatistics(parts []dayparts.Part, _ Range) Statistics {
	return s.delivery.TimeToRestore(parts)
}

func (s *Store) timingStatistics(parts []dayparts.Part, _ Range) Statistics {
	return s.delivery.Timing(parts)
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
//     (dayparts.Quantile);
//   - max: max, n;
//   - last: value, the last value of the part measured last, n. Of parts whose last values were
//     measured at one moment (two repositories' rows of one day, in a read of repositories) it is
//     the one written later (lastBefore: the write that began later, then the later reading of
//     one write), the order a logged eval's row of the whole project breaks the same tie by
//     (addParts), whatever order the parts come in.
func aggStatistics(agg string, parts []dayparts.Part, series string) Statistics {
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
	folded := dayparts.FoldSeries(parts, series)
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
		if samples := dayparts.MergedSamples(parts, series); samples.Len() > 0 {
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
