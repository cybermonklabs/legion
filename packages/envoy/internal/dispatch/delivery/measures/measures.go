package measures

import (
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

const day = 24 * time.Hour

type Window struct{ From, To time.Time }

type PR struct {
	ID            string
	CreatedAt     time.Time
	MergedAt      time.Time
	FirstCommitAt *time.Time
	DeployRunID   *int64
	DeployedAt    *time.Time
	LeadTimed     bool
	Rework        bool
}

func PROf(pr delivery.DeliveryPullRequest) PR {
	measured := PR{
		ID: pr.Repo + "#" + strconv.Itoa(pr.Number), CreatedAt: *pr.CreatedAt, MergedAt: *pr.MergedAt,
		FirstCommitAt: pr.FirstCommitAt, Rework: pr.Rework,
	}
	if pr.Deploy != nil {
		deployedAt := pr.Deploy.DeployedAt
		measured.DeployRunID, measured.DeployedAt, measured.LeadTimed = pr.Deploy.RunID, &deployedAt, pr.Deploy.LeadTimed
	}
	return measured
}

type Run struct {
	ID                int64
	StartedAt         time.Time
	Conclusion        *delivery.DeliveryRunConclusion
	ReachedProduction bool
	ShippedPRs        int
}

type Flag struct {
	Broken, Fix string
	Kind        string
	State       string
}

type Spread struct {
	MedianMinutes *float64 `json:"median_minutes"`
	P90Minutes    *float64 `json:"p90_minutes"`
	MaxMinutes    *float64 `json:"max_minutes"`
}

type DailyPoint struct {
	Day               string   `json:"day"`
	Partial           bool     `json:"partial"`
	Deploys           int      `json:"deploys"`
	Concluded         int      `json:"concluded"`
	ReachedProduction int      `json:"reached_production"`
	Cancelled         int      `json:"cancelled"`
	RunSuccessRate    *float64 `json:"run_success_rate"`
}

type FlagCounts struct {
	Confirmed int     `json:"confirmed"`
	Pending   int     `json:"pending"`
	Rejected  int     `json:"rejected"`
	Reverts   int     `json:"reverts"`
	Total     int     `json:"total"`
	Rate      float64 `json:"rate"`
}

type DeployFlagCounts struct {
	FlagCounts
	ConfirmedOrPending int     `json:"confirmed_or_pending"`
	UpperBoundRate     float64 `json:"upper_bound_rate"`
}

type DeployFrequency struct {
	SuccessfulDeploys int     `json:"successful_deploys"`
	DeploysWithPRs    int     `json:"deploys_with_prs"`
	PerDay            float64 `json:"per_day"`
	WithPRsPerDay     float64 `json:"with_prs_per_day"`
}

type LeadTime struct {
	MergeToProduction       Spread `json:"merge_to_production"`
	FirstCommitToProduction Spread `json:"first_commit_to_production"`
	OpenedToProduction      Spread `json:"opened_to_production"`
	OpenedToMerge           Spread `json:"opened_to_merge"`
}

type ChangeFailureRate struct {
	PerPR     FlagCounts       `json:"per_pr"`
	PerDeploy DeployFlagCounts `json:"per_deploy"`
}

type TimeToRestore struct {
	MedianMinutes *float64 `json:"median_minutes"`
}

type DeployRunSuccess struct {
	Concluded         int      `json:"concluded"`
	ReachedProduction int      `json:"reached_production"`
	Cancelled         int      `json:"cancelled"`
	Rate              *float64 `json:"rate"`
}

type Result struct {
	DeployFrequency   DeployFrequency   `json:"deploy_frequency"`
	LeadTime          LeadTime          `json:"lead_time"`
	ChangeFailureRate ChangeFailureRate `json:"change_failure_rate"`
	TimeToRestore     TimeToRestore     `json:"time_to_restore"`
	ReworkShare       float64           `json:"rework_share"`
	DeployRunSuccess  DeployRunSuccess  `json:"deploy_run_success"`
	Daily             []DailyPoint      `json:"daily"`
}

type Targets struct {
	DeploysPerDay              float64 `json:"deploys_per_day"`
	ChangeFailureRate          float64 `json:"change_failure_rate"`
	MergeToProductionMinutes   float64 `json:"merge_to_production_minutes"`
	OpenedToMergeMedianMinutes float64 `json:"opened_to_merge_median_minutes"`
	DeployRunSuccessRate       float64 `json:"deploy_run_success_rate"`
	UnownedP0                  int     `json:"unowned_p0"`
}

var DefaultTargets = Targets{
	DeploysPerDay:              20,
	ChangeFailureRate:          0.05,
	MergeToProductionMinutes:   45,
	OpenedToMergeMedianMinutes: 60,
	DeployRunSuccessRate:       0.9,
	UnownedP0:                  0,
}

type Status struct {
	DeploysPerDay               bool  `json:"deploys_per_day"`
	ChangeFailureRate           *bool `json:"change_failure_rate"`
	ChangeFailureRateUpperBound *bool `json:"change_failure_rate_upper_bound"`
	MergeToProductionMedian     *bool `json:"merge_to_production_median"`
	MergeToProduction           *bool `json:"merge_to_production"`
	OpenedToMerge               *bool `json:"opened_to_merge"`
	DeployRunSuccess            *bool `json:"deploy_run_success"`
	UnownedP0                   bool  `json:"unowned_p0"`
}

func Quantile(sorted []float64, p float64) float64 {
	return SortedSamples{merged: sorted, n: len(sorted)}.Quantile(p)
}

func minutesBetween(a, b time.Time) float64 {
	return float64(b.Sub(a)) / float64(time.Minute)
}

func concluded(run Run) bool {
	if run.Conclusion == nil {
		return false
	}
	class := cievidence.Conclusion(*run.Conclusion).Class()
	return class == cievidence.ClassPass || class == cievidence.ClassFail
}

func cancelled(run Run) bool {
	return run.Conclusion != nil && cievidence.Conclusion(*run.Conclusion).Class() == cievidence.ClassCancelled
}

func Midnight(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func windowDays(window Window) []time.Time {
	first := Midnight(window.From)
	last := Midnight(window.To)
	if last.Equal(window.To) {
		last = last.Add(-day)
	}
	if last.Before(first) {
		last = first
	}
	var days []time.Time
	for d := first; !d.After(last); d = d.Add(day) {
		days = append(days, d)
	}
	return days
}

func DeployFrequencyDay(day time.Time, runs []Run) []DayPart {
	successful, withPRs := 0, 0
	for _, run := range runs {
		if run.ReachedProduction {
			successful++
			if run.ShippedPRs > 0 {
				withPRs++
			}
		}
	}
	return []DayPart{CountPart(day, SeriesDeploys, successful, map[string]float64{CountWithPRs: float64(withPRs)})}
}

func DeployRunSuccessDay(day time.Time, runs []Run) []DayPart {
	concludedRuns, reached, cancelledRuns := 0, 0, 0
	for _, run := range runs {
		if concluded(run) {
			concludedRuns++
			if run.ReachedProduction {
				reached++
			}
		}
		if cancelled(run) {
			cancelledRuns++
		}
	}
	return []DayPart{RatioPart(day, SeriesRuns, reached, concludedRuns, map[string]float64{CountCancelled: float64(cancelledRuns)})}
}

func MergeToProductionDay(day time.Time, prs []PR) []DayPart {
	return leadTimeDay(day, prs, func(pr PR) (float64, bool) {
		deployedAt := pr.leadTimeEnd()
		if deployedAt == nil {
			return 0, false
		}
		return minutesBetween(pr.MergedAt, *deployedAt), true
	})
}

func FirstCommitToProductionDay(day time.Time, prs []PR) []DayPart {
	return leadTimeDay(day, prs, func(pr PR) (float64, bool) {
		deployedAt := pr.leadTimeEnd()
		if deployedAt == nil || pr.FirstCommitAt == nil {
			return 0, false
		}
		return minutesBetween(*pr.FirstCommitAt, *deployedAt), true
	})
}

func OpenToProductionDay(day time.Time, prs []PR) []DayPart {
	return leadTimeDay(day, prs, func(pr PR) (float64, bool) {
		deployedAt := pr.leadTimeEnd()
		if deployedAt == nil {
			return 0, false
		}
		return minutesBetween(pr.CreatedAt, *deployedAt), true
	})
}

func (pr PR) leadTimeEnd() *time.Time {
	if !pr.LeadTimed {
		return nil
	}
	return pr.DeployedAt
}

func OpenToMergeDay(day time.Time, prs []PR) []DayPart {
	return leadTimeDay(day, prs, func(pr PR) (float64, bool) {
		return minutesBetween(pr.CreatedAt, pr.MergedAt), true
	})
}

func leadTimeDay(day time.Time, prs []PR, minutesOf func(PR) (float64, bool)) []DayPart {
	var minutes []float64
	for _, pr := range prs {
		if value, timed := minutesOf(pr); timed {
			minutes = append(minutes, value)
		}
	}
	return []DayPart{SamplesPart(day, SeriesMinutes, minutes, nil)}
}

func ReworkShareDay(day time.Time, prs []PR) []DayPart {
	rework := 0
	for _, pr := range prs {
		if pr.Rework {
			rework++
		}
	}
	return []DayPart{RatioPart(day, SeriesPRs, rework, len(prs), nil)}
}

type JudgedFlag struct {
	Flag
	Broken PR
	Fix    *PR
}

func (f JudgedFlag) Day() time.Time {
	if f.Broken.DeployedAt != nil {
		return Midnight(*f.Broken.DeployedAt)
	}
	return Midnight(f.Broken.MergedAt)
}

func judgeFlags(prs []PR, flags []Flag) []JudgedFlag {
	if len(flags) == 0 {
		return nil
	}
	byID := make(map[string]PR, len(prs))
	for _, pr := range prs {
		byID[pr.ID] = pr
	}
	var judged []JudgedFlag
	for _, flag := range flags {
		broken, ok := byID[flag.Broken]
		if !ok {
			continue
		}
		flagged := JudgedFlag{Flag: flag, Broken: broken}
		if fix, ok := byID[flag.Fix]; ok {
			flagged.Fix = &fix
		}
		judged = append(judged, flagged)
	}
	return judged
}

func ChangeFailureRateDay(day time.Time, prs []PR, runs []Run, flags []JudgedFlag) []DayPart {
	successful := 0
	for _, run := range runs {
		if run.ReachedProduction {
			successful++
		}
	}
	var confirmed, pending, rejected, reverts int
	confirmedDeploys, pendingDeploys, rejectedDeploys := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	for _, flag := range flags {
		var deploys map[int64]bool
		switch flag.State {
		case "confirmed":
			confirmed++
			if flag.Kind == "revert" {
				reverts++
			}
			deploys = confirmedDeploys
		case "pending":
			pending++
			deploys = pendingDeploys
		case "rejected":
			rejected++
			deploys = rejectedDeploys
		default:
			continue
		}
		if flag.Broken.DeployRunID != nil {
			deploys[*flag.Broken.DeployRunID] = true
		}
	}
	confirmedOrPending := len(confirmedDeploys)
	for run := range pendingDeploys {
		if !confirmedDeploys[run] {
			confirmedOrPending++
		}
	}
	return []DayPart{
		RatioPart(day, SeriesPerDeploy, len(confirmedDeploys), successful, map[string]float64{
			CountPending: float64(len(pendingDeploys)), CountRejected: float64(len(rejectedDeploys)),
		}),
		RatioPart(day, SeriesUpperBound, confirmedOrPending, successful, nil),
		RatioPart(day, SeriesPerPR, confirmed, len(prs), map[string]float64{
			CountPending: float64(pending), CountRejected: float64(rejected), CountReverts: float64(reverts),
		}),
	}
}

func TimeToRestoreDay(day time.Time, flags []JudgedFlag) []DayPart {
	var minutes []float64
	for _, flag := range flags {
		if flag.State == "confirmed" && flag.Fix != nil && flag.Broken.DeployedAt != nil && flag.Fix.DeployedAt != nil {
			minutes = append(minutes, minutesBetween(*flag.Broken.DeployedAt, *flag.Fix.DeployedAt))
		}
	}
	return []DayPart{SamplesPart(day, SeriesMinutes, minutes, nil)}
}

func FoldDeployFrequency(parts []DayPart, window Window) *DeployFrequency {
	deploys := FoldSeries(parts, SeriesDeploys)
	if deploys.Parts == 0 {
		return nil
	}
	windowDays := float64(window.To.Sub(window.From)) / float64(day)
	withPRs := deploys.Counts[CountWithPRs]
	return &DeployFrequency{
		SuccessfulDeploys: int(deploys.Sum),
		DeploysWithPRs:    int(withPRs),
		PerDay:            deploys.Sum / windowDays,
		WithPRsPerDay:     withPRs / windowDays,
	}
}

func FoldDeployRunSuccess(parts []DayPart) *DeployRunSuccess {
	runs := FoldSeries(parts, SeriesRuns)
	if runs.Parts == 0 {
		return nil
	}
	return &DeployRunSuccess{
		Concluded:         int(runs.Den),
		ReachedProduction: int(runs.Num),
		Cancelled:         int(runs.Counts[CountCancelled]),
		Rate:              runs.share(),
	}
}

func FoldLeadTime(parts []DayPart) LeadTimeCell {
	sorted := MergedSamples(parts, SeriesMinutes)
	cell := LeadTimeCell{N: sorted.Len()}
	if sorted.Len() == 0 {
		return cell
	}
	cell.MedianMinutes = new(sorted.Quantile(0.5))
	cell.P90Minutes = new(sorted.Quantile(0.9))
	cell.MaxMinutes = new(sorted.Max())
	return cell
}

func FoldReworkShare(parts []DayPart) *float64 {
	return FoldSeries(parts, SeriesPRs).share()
}

func FoldChangeFailureRate(parts []DayPart) ChangeFailureRate {
	perDeploy := FoldSeries(parts, SeriesPerDeploy)
	upperBound := FoldSeries(parts, SeriesUpperBound)
	perPR := FoldSeries(parts, SeriesPerPR)
	if perDeploy.Parts+upperBound.Parts+perPR.Parts == 0 {
		return ChangeFailureRate{}
	}
	reverts := int(perPR.Counts[CountReverts])
	return ChangeFailureRate{
		PerPR: FlagCounts{
			Confirmed: int(perPR.Num),
			Pending:   int(perPR.Counts[CountPending]),
			Rejected:  int(perPR.Counts[CountRejected]),
			Reverts:   reverts,
			Total:     int(perPR.Den),
			Rate:      ValueOrZero(perPR.share()),
		},
		PerDeploy: DeployFlagCounts{
			FlagCounts: FlagCounts{
				Confirmed: int(perDeploy.Num),
				Pending:   int(perDeploy.Counts[CountPending]),
				Rejected:  int(perDeploy.Counts[CountRejected]),
				Reverts:   reverts,
				Total:     int(perDeploy.Den),
				Rate:      ValueOrZero(perDeploy.share()),
			},
			ConfirmedOrPending: int(upperBound.Num),
			UpperBoundRate:     ValueOrZero(upperBound.share()),
		},
	}
}

func FoldTimeToRestore(parts []DayPart) TimeToRestore {
	sorted := MergedSamples(parts, SeriesMinutes)
	if sorted.Len() == 0 {
		return TimeToRestore{}
	}
	return TimeToRestore{MedianMinutes: new(sorted.Quantile(0.5))}
}

func DailySeries(deploys, runs []DayPart, window Window) []DailyPoint {
	deploysByDay, runsByDay := partsByDay(deploys), partsByDay(runs)
	var points []DailyPoint
	for _, d := range windowDays(window) {
		point := DailyPoint{
			Day:     utcDay(d),
			Partial: d.Before(window.From) || d.Add(day-time.Millisecond).After(window.To),
		}
		if frequency := FoldDeployFrequency(deploysByDay[point.Day], Window{From: d, To: d.Add(day)}); frequency != nil {
			point.Deploys = frequency.SuccessfulDeploys
		}
		if success := FoldDeployRunSuccess(runsByDay[point.Day]); success != nil {
			point.Concluded, point.ReachedProduction, point.Cancelled = success.Concluded, success.ReachedProduction, success.Cancelled
			point.RunSuccessRate = success.Rate
		}
		points = append(points, point)
	}
	return points
}

type deliveryRows struct {
	day   time.Time
	prs   []PR
	runs  []Run
	flags []JudgedFlag
}

func deliveryDays(prs []PR, runs []Run, flags []Flag, window Window) []*deliveryRows {
	byDay := map[time.Time]*deliveryRows{}
	rowsOn := func(t time.Time) *deliveryRows {
		d := Midnight(t)
		if byDay[d] == nil {
			byDay[d] = &deliveryRows{day: d}
		}
		return byDay[d]
	}
	for _, d := range windowDays(window) {
		rowsOn(d)
	}
	for _, pr := range prs {
		rows := rowsOn(pr.MergedAt)
		rows.prs = append(rows.prs, pr)
	}
	for _, run := range runs {
		rows := rowsOn(run.StartedAt)
		rows.runs = append(rows.runs, run)
	}
	for _, flag := range judgeFlags(prs, flags) {
		rows := rowsOn(flag.Day())
		rows.flags = append(rows.flags, flag)
	}
	return slices.SortedFunc(maps.Values(byDay), func(a, b *deliveryRows) int { return a.day.Compare(b.day) })
}

func Compute(prs []PR, runs []Run, flags []Flag, window Window) Result {
	var frequency, success, mergeToProduction, firstCommitToProduction, openedToProduction, openedToMerge, rework, changeFailure, restore []DayPart
	for _, rows := range deliveryDays(prs, runs, flags, window) {
		frequency = append(frequency, DeployFrequencyDay(rows.day, rows.runs)...)
		success = append(success, DeployRunSuccessDay(rows.day, rows.runs)...)
		mergeToProduction = append(mergeToProduction, MergeToProductionDay(rows.day, rows.prs)...)
		firstCommitToProduction = append(firstCommitToProduction, FirstCommitToProductionDay(rows.day, rows.prs)...)
		openedToProduction = append(openedToProduction, OpenToProductionDay(rows.day, rows.prs)...)
		openedToMerge = append(openedToMerge, OpenToMergeDay(rows.day, rows.prs)...)
		rework = append(rework, ReworkShareDay(rows.day, rows.prs)...)
		changeFailure = append(changeFailure, ChangeFailureRateDay(rows.day, rows.prs, rows.runs, rows.flags)...)
		restore = append(restore, TimeToRestoreDay(rows.day, rows.flags)...)
	}
	spread := func(parts []DayPart) Spread {
		cell := FoldLeadTime(parts)
		return Spread{MedianMinutes: cell.MedianMinutes, P90Minutes: cell.P90Minutes, MaxMinutes: cell.MaxMinutes}
	}
	return Result{
		DeployFrequency: *FoldDeployFrequency(frequency, window),
		LeadTime: LeadTime{
			MergeToProduction:       spread(mergeToProduction),
			FirstCommitToProduction: spread(firstCommitToProduction),
			OpenedToProduction:      spread(openedToProduction),
			OpenedToMerge:           spread(openedToMerge),
		},
		ChangeFailureRate: FoldChangeFailureRate(changeFailure),
		TimeToRestore:     FoldTimeToRestore(restore),
		ReworkShare:       ValueOrZero(FoldReworkShare(rework)),
		DeployRunSuccess:  *FoldDeployRunSuccess(success),
		Daily:             DailySeries(frequency, success, window),
	}
}

func KPIStatus(result Result, unownedP0 int, targets Targets) Status {
	under := func(value *float64, target float64) *bool {
		if value == nil {
			return nil
		}
		met := *value < target
		return &met
	}
	cfr := result.ChangeFailureRate.PerDeploy
	var cfrMet, cfrUpperMet *bool
	if cfr.Total > 0 {
		cfrMet = under(&cfr.Rate, targets.ChangeFailureRate)
		cfrUpperMet = under(&cfr.UpperBoundRate, targets.ChangeFailureRate)
	}
	var runSuccessMet *bool
	if rate := result.DeployRunSuccess.Rate; rate != nil {
		met := *rate >= targets.DeployRunSuccessRate
		runSuccessMet = &met
	}
	merge := result.LeadTime.MergeToProduction
	return Status{
		DeploysPerDay:               result.DeployFrequency.PerDay >= targets.DeploysPerDay,
		ChangeFailureRate:           cfrMet,
		ChangeFailureRateUpperBound: cfrUpperMet,
		MergeToProductionMedian:     under(merge.MedianMinutes, targets.MergeToProductionMinutes),
		MergeToProduction:           under(merge.MaxMinutes, targets.MergeToProductionMinutes),
		OpenedToMerge:               under(result.LeadTime.OpenedToMerge.MedianMinutes, targets.OpenedToMergeMedianMinutes),
		DeployRunSuccess:            runSuccessMet,
		UnownedP0:                   unownedP0 == targets.UnownedP0,
	}
}
