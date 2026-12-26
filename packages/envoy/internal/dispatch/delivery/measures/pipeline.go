package measures

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
)

const ShownDayCount = 7

const SlowestJobs = 5

const SlowestMinResults = 50

const FailingWindow = 24 * time.Hour

type Outcome string

const (
	OutcomeSuccess   Outcome = "success"
	OutcomeFailure   Outcome = "failure"
	OutcomeCancelled Outcome = "cancelled"
)

func OutcomeOf[C ~string](conclusion *C) (Outcome, bool) {
	if conclusion == nil {
		return "", false
	}
	switch cievidence.Conclusion(*conclusion).Class() {
	case cievidence.ClassPass:
		return OutcomeSuccess, true
	case cievidence.ClassFail:
		return OutcomeFailure, true
	case cievidence.ClassCancelled:
		return OutcomeCancelled, true
	default:
		return "", false
	}
}

func (o Outcome) timed() bool { return o == OutcomeSuccess || o == OutcomeFailure }

type Cell struct {
	N             int      `json:"n"`
	MedianMinutes *float64 `json:"median_minutes"`
	P90Minutes    *float64 `json:"p90_minutes"`
	Success       int      `json:"success"`
	Failure       int      `json:"failure"`
	Cancelled     int      `json:"cancelled"`
	SuccessRate   *float64 `json:"success_rate"`
}

type Day struct {
	Day     string `json:"day"`
	Partial bool   `json:"partial"`
	Cell
}

type Timing struct {
	Days  []Day `json:"days"`
	Total Cell  `json:"total"`
}

type sample struct {
	outcome Outcome
	minutes *float64
}

type JobTiming struct {
	Name string `json:"name"`
	Timing
}

type DeployJobTiming struct {
	Job string `json:"job"`
	Timing
}

type FailingJob struct {
	Name         string    `json:"name"`
	Failures     int       `json:"failures"`
	Results      int       `json:"results"`
	LastFailedAt time.Time `json:"last_failed_at"`
	LastRunURL   string    `json:"last_run_url"`
}

type LeadTimeCell struct {
	N             int      `json:"n"`
	MedianMinutes *float64 `json:"median_minutes"`
	P90Minutes    *float64 `json:"p90_minutes"`
	MaxMinutes    *float64 `json:"max_minutes"`
}

type LeadTimeDay struct {
	Day     string `json:"day"`
	Partial bool   `json:"partial"`
	LeadTimeCell
}

type LeadTimeTiming struct {
	Days  []LeadTimeDay `json:"days"`
	Total LeadTimeCell  `json:"total"`
}

func ShownDays(now time.Time) []string {
	first := WindowStart(now)
	days := make([]string, ShownDayCount)
	for i := range days {
		days[i] = first.AddDate(0, 0, i).Format(time.DateOnly)
	}
	return days
}

func WindowStart(now time.Time) time.Time {
	return Midnight(now).AddDate(0, 0, -(ShownDayCount - 1))
}

func roundTo(x float64, places int) float64 {
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', places, 64), 64)
	if err != nil {
		panic("measures: a formatted float does not parse: " + err.Error())
	}
	return rounded
}

func timingPart(day time.Time, series string, samples []sample) DayPart {
	var minutes []float64
	counts := map[string]float64{CountSuccess: 0, CountFailure: 0, CountCancelled: 0}
	for _, result := range samples {
		switch result.outcome {
		case OutcomeSuccess:
			counts[CountSuccess]++
		case OutcomeFailure:
			counts[CountFailure]++
		case OutcomeCancelled:
			counts[CountCancelled]++
		}
		if result.outcome.timed() && result.minutes != nil {
			minutes = append(minutes, *result.minutes)
		}
	}
	return SamplesPart(day, series, minutes, counts)
}

func cellOf(parts []DayPart, series string) Cell {
	sorted := MergedSamples(parts, series)
	counts := FoldSeries(parts, series).Counts
	result := Cell{
		N:         sorted.Len(),
		Success:   int(counts[CountSuccess]),
		Failure:   int(counts[CountFailure]),
		Cancelled: int(counts[CountCancelled]),
	}
	if sorted.Len() > 0 {
		result.MedianMinutes = new(roundTo(sorted.Quantile(0.5), 1))
		result.P90Minutes = new(roundTo(sorted.Quantile(0.9), 1))
	}
	if decided := result.Success + result.Failure; decided > 0 {
		result.SuccessRate = new(roundTo(float64(result.Success)/float64(decided), 4))
	}
	return result
}

func FoldTiming(parts []DayPart) Cell {
	return cellOf(parts, SeriesMinutes)
}

func timingByDay(parts []DayPart, days []string, fold func([]DayPart) Cell) Timing {
	perDay, total := foldShownDays(parts, days, fold, func(day string, partial bool, cell Cell) Day {
		return Day{Day: day, Partial: partial, Cell: cell}
	})
	return Timing{Days: perDay, Total: total}
}

func foldShownDays[C, D any](parts []DayPart, days []string, fold func([]DayPart) C, dayOf func(day string, partial bool, cell C) D) ([]D, C) {
	byDay := partsByDay(parts)
	perDay := make([]D, len(days))
	var shown []DayPart
	for i, d := range days {
		perDay[i] = dayOf(d, i == len(days)-1, fold(byDay[d]))
		shown = append(shown, byDay[d]...)
	}
	return perDay, fold(shown)
}

func onShownDays[T any](rows []T, timeOf func(T) time.Time, days []string) ([]time.Time, [][]T) {
	midnights := make([]time.Time, len(days))
	index := make(map[string]int, len(days))
	for i, d := range days {
		parsed, err := time.Parse(time.DateOnly, d)
		if err != nil {
			panic("measures: a shown day is not a date: " + err.Error())
		}
		midnights[i], index[d] = parsed, i
	}
	byDay := make([][]T, len(days))
	for _, row := range rows {
		if i, shown := index[utcDay(timeOf(row))]; shown {
			byDay[i] = append(byDay[i], row)
		}
	}
	return midnights, byDay
}

func utcDay(t time.Time) string {
	return t.UTC().Format(time.DateOnly)
}

func elapsedMinutes(start, end *time.Time) *float64 {
	if start == nil || end == nil {
		return nil
	}
	return new(minutesBetween(*start, *end))
}

func PRChecksDay(day time.Time, runs []deliverydata.DeliveryRun, jobsByRun map[int64][]deliverydata.DeliveryRunJob) []DayPart {
	runSamples := make([]sample, 0, len(runs))
	jobSamples := map[string][]sample{}
	for _, run := range runs {
		outcome, ok := OutcomeOf(run.Conclusion)
		if !ok {
			continue
		}
		result := sample{outcome: outcome}
		if outcome.timed() {
			result.minutes = elapsedMinutes(&run.StartedAt, run.CompletedAt)
		}
		runSamples = append(runSamples, result)
		if !outcome.timed() {
			continue
		}
		for _, job := range jobsByRun[run.RunID] {
			jobOutcome, ok := OutcomeOf(job.Conclusion)
			if !ok || !jobOutcome.timed() {
				continue
			}
			var minutes *float64
			if job.StartedAt != nil && job.CompletedAt != nil {
				minutes = new(math.Round(job.CompletedAt.Sub(*job.StartedAt).Seconds()) / 60)
			}
			jobSamples[job.Name] = append(jobSamples[job.Name], sample{outcome: jobOutcome, minutes: minutes})
		}
	}
	parts := []DayPart{timingPart(day, SeriesMinutes, runSamples)}
	for _, name := range slices.Sorted(maps.Keys(jobSamples)) {
		parts = append(parts, timingPart(day, JobSeriesPrefix+name, jobSamples[name]))
	}
	return parts
}

func jobTimings(parts []DayPart, days []string) map[string]Timing {
	bySeries := map[string][]DayPart{}
	for _, part := range parts {
		if strings.HasPrefix(part.Series, JobSeriesPrefix) {
			bySeries[part.Series] = append(bySeries[part.Series], part)
		}
	}
	timings := make(map[string]Timing, len(bySeries))
	for series, jobParts := range bySeries {
		timings[strings.TrimPrefix(series, JobSeriesPrefix)] = timingByDay(jobParts, days, func(parts []DayPart) Cell { return cellOf(parts, series) })
	}
	return timings
}

func FoldSlowestJobs(parts []DayPart, days []string, minResults int) []JobTiming {
	slowest := []JobTiming{}
	for name, timing := range jobTimings(parts, days) {
		if timing.Total.N >= max(minResults, 1) {
			slowest = append(slowest, JobTiming{Name: name, Timing: timing})
		}
	}
	slices.SortFunc(slowest, func(a, b JobTiming) int {
		if c := cmp.Compare(*b.Total.MedianMinutes, *a.Total.MedianMinutes); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return slowest
}

func prChecksParts(runs []deliverydata.DeliveryRun, jobsByRun map[int64][]deliverydata.DeliveryRunJob, days []string) []DayPart {
	midnights, byDay := onShownDays(runs, func(run deliverydata.DeliveryRun) time.Time { return run.StartedAt }, days)
	var parts []DayPart
	for i, d := range midnights {
		parts = append(parts, PRChecksDay(d, byDay[i], jobsByRun)...)
	}
	return parts
}

func PRChecks(runs []deliverydata.DeliveryRun, jobsByRun map[int64][]deliverydata.DeliveryRunJob, days []string, end time.Time, rollupJob string, slowestMinResults int) (run Timing, slowest []JobTiming, failing []FailingJob) {
	parts := prChecksParts(runs, jobsByRun, days)
	ranked := FoldSlowestJobs(parts, days, slowestMinResults)
	return timingByDay(parts, days, FoldTiming), ranked[:min(len(ranked), SlowestJobs)], FailingJobs(runs, jobsByRun, end, rollupJob)
}

func FailingJobs(runs []deliverydata.DeliveryRun, jobsByRun map[int64][]deliverydata.DeliveryRunJob, end time.Time, rollupJob string) []FailingJob {
	horizon := end.Add(-FailingWindow)
	var recent []deliverydata.DeliveryRun
	for _, run := range runs {
		outcome, ok := OutcomeOf(run.Conclusion)
		if ok && outcome.timed() && run.CompletedAt != nil && !run.CompletedAt.Before(horizon) && !run.CompletedAt.After(end) {
			recent = append(recent, run)
		}
	}
	slices.SortFunc(recent, func(a, b deliverydata.DeliveryRun) int {
		return cmp.Or(a.CompletedAt.Compare(*b.CompletedAt), cmp.Compare(a.RunID, b.RunID))
	})
	tallies := map[string]*FailingJob{}
	for _, run := range recent {
		for _, job := range jobsByRun[run.RunID] {
			outcome, ok := OutcomeOf(job.Conclusion)
			if !ok || !outcome.timed() || (rollupJob != "" && job.Name == rollupJob) || deliverydata.IsSummaryOrGuardJob(job.Name) {
				continue
			}
			tally, seen := tallies[job.Name]
			if !seen {
				tally = &FailingJob{Name: job.Name}
				tallies[job.Name] = tally
			}
			tally.Results++
			if outcome == OutcomeFailure {
				tally.Failures++
				tally.LastFailedAt = *run.CompletedAt
				tally.LastRunURL = run.URL
			}
		}
	}
	failing := []FailingJob{}
	for _, tally := range tallies {
		if tally.Failures > 0 {
			failing = append(failing, *tally)
		}
	}
	slices.SortFunc(failing, func(a, b FailingJob) int {
		if c := cmp.Compare(b.Failures, a.Failures); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return failing
}

type DeployJobCardID string

type DeployJobCard struct {
	CardID DeployJobCardID
	deliverydata.Production
}

const (
	CardProductionApply DeployJobCardID = "production_apply"
	CardStagingE2E      DeployJobCardID = "staging_e2e"
	CardStagingApply    DeployJobCardID = "staging_apply"
)

func DeployCards(settings delivery.DeliverySettings) []DeployJobCard {
	cards := []DeployJobCard{{CardID: CardProductionApply, Production: settings.Production()}}
	for _, optional := range []struct {
		cardID DeployJobCardID
		name   *string
	}{
		{CardStagingE2E, settings.StagingE2EJobName},
		{CardStagingApply, settings.StagingApplyJobName},
	} {
		if optional.name != nil {
			cards = append(cards, DeployJobCard{CardID: optional.cardID, Production: deliverydata.Production{JobNames: []string{*optional.name}}})
		}
	}
	return cards
}

func DeployCardJobNames(cards []DeployJobCard) []string {
	var names []string
	for _, card := range cards {
		names = append(names, card.JobNames...)
	}
	return names
}

func DeployJobsDay(day time.Time, runs []deliverydata.DeliveryRun, jobsByRun map[int64][]deliverydata.DeliveryRunJob, cards []DeployJobCard) map[DeployJobCardID][]DayPart {
	samples := make([][]sample, len(cards))
	cardOf := map[string]int{}
	for i, card := range cards {
		for _, name := range card.JobNames {
			if _, taken := cardOf[name]; !taken {
				cardOf[name] = i
			}
		}
	}
	cardJobs := make([][]deliverydata.DeliveryRunJob, len(cards))
	for _, run := range runs {
		for i := range cardJobs {
			cardJobs[i] = cardJobs[i][:0]
		}
		for _, job := range jobsByRun[run.RunID] {
			if i, followed := cardOf[job.Name]; followed {
				cardJobs[i] = append(cardJobs[i], job)
			}
		}
		for i, jobs := range cardJobs {
			job := cards[i].Job(jobs)
			if job == nil {
				continue
			}
			outcome, ok := OutcomeOf(cards[i].Conclusion(*job))
			if !ok {
				continue
			}
			result := sample{outcome: outcome}
			if outcome.timed() {
				result.minutes = elapsedMinutes(job.StartedAt, job.CompletedAt)
			}
			samples[i] = append(samples[i], result)
		}
	}
	parts := make(map[DeployJobCardID][]DayPart, len(cards))
	for i, card := range cards {
		parts[card.CardID] = []DayPart{timingPart(day, SeriesMinutes, samples[i])}
	}
	return parts
}

func DeployJobs(runs []deliverydata.DeliveryRun, jobsByRun map[int64][]deliverydata.DeliveryRunJob, cards []DeployJobCard, days []string) map[DeployJobCardID]DeployJobTiming {
	midnights, byDay := onShownDays(runs, func(run deliverydata.DeliveryRun) time.Time { return run.StartedAt }, days)
	parts := make(map[DeployJobCardID][]DayPart, len(cards))
	for i, d := range midnights {
		for card, cardParts := range DeployJobsDay(d, byDay[i], jobsByRun, cards) {
			parts[card] = append(parts[card], cardParts...)
		}
	}
	timings := make(map[DeployJobCardID]DeployJobTiming, len(cards))
	for _, card := range cards {
		timings[card.CardID] = DeployJobTiming{Job: strings.Join(card.JobNames, " or "), Timing: timingByDay(parts[card.CardID], days, FoldTiming)}
	}
	return timings
}

func leadTimeByDay(parts []DayPart, days []string) LeadTimeTiming {
	perDay, total := foldShownDays(parts, days, FoldLeadTime, func(day string, partial bool, cell LeadTimeCell) LeadTimeDay {
		return LeadTimeDay{Day: day, Partial: partial, LeadTimeCell: cell}
	})
	return LeadTimeTiming{Days: perDay, Total: total}
}

func LeadTimes(prs []PR, days []string) (mergeToProduction, openedToMerge LeadTimeTiming) {
	midnights, byDay := onShownDays(prs, func(pr PR) time.Time { return pr.MergedAt }, days)
	var merged, opened []DayPart
	for i, d := range midnights {
		merged = append(merged, MergeToProductionDay(d, byDay[i])...)
		opened = append(opened, OpenToMergeDay(d, byDay[i])...)
	}
	return leadTimeByDay(merged, days), leadTimeByDay(opened, days)
}
