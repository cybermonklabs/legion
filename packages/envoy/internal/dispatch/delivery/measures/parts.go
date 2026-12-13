package measures

import "github.com/sjawhar/envoy/internal/dispatch/dayparts"

// Every delivery and CI number is one rule split in two (dispatch://INFRA-2916, R7 and R12): a day
// builder (the functions named <Measure>Day) turns the rows of one UTC day into that day's parts,
// and one exported fold (the functions named Fold<Measure>) turns any set of parts into the
// answer. The delivery routes build the parts of their window's days from the rows they read and
// fold them (Compute, PRChecks, DeployJobs, LeadTimes). A later slice of cybermonklabs/legion#3976
// stores the parts as day rows and folds them through the same folds, so each rule has one
// statement and a read that both families serve has one answer.
//
// A fold reads the parts of its own series and passes over the rest, so it can be handed every
// part of its eval. A count or a sum adds Sum; a share is the summed Num over the summed Den, never
// the mean of the days' shares; a quantile reads dayparts.SortedSamples.Quantile over every sample
// of the days in ascending order (dayparts.MergedSamples), which is the quantile of every value of
// those days, never the mean of the days' quantiles. For pointer-returning folds (FoldDeployFrequency,
// FoldDeployRunSuccess, FoldReworkShare), a set that holds no part of the fold's series reads nil,
// never 0, while a part built for a day with no rows is a zero part and reads as zero counts (and
// nil shares). Value-returning cell folds (FoldLeadTime, FoldTiming, FoldTimeToRestore) return a
// zero-count struct with nil quantile and rate pointers when no sample or result is present, and
// FoldChangeFailureRate returns zero failure counts and rates in this slice (no failure source),
// with its totals still counted.

// The series the delivery and CI evals' parts are named by.
const (
	// SeriesDeploys is deploy-frequency's: the successful deploys (a sum).
	SeriesDeploys = "deploys"
	// SeriesRuns is deploy-run-success's: the runs that reached production over those that
	// concluded (a share).
	SeriesRuns = "runs"
	// SeriesPRs is rework-share's: the rework pull requests over every one (a share).
	SeriesPRs = "prs"
	// SeriesPerDeploy, SeriesUpperBound and SeriesPerPR are change-fail-rate's three shares.
	SeriesPerDeploy  = "per_deploy"
	SeriesUpperBound = "upper_bound"
	SeriesPerPR      = "per_pr"
	// SeriesMinutes is the minutes of every lead time, of failed-deploy-recovery and of each CI
	// eval (a quantile).
	SeriesMinutes = "minutes"
	// JobSeriesPrefix and a job's name are pr-ci's series of that one job (a quantile): the
	// series the slowest-jobs table ranks.
	JobSeriesPrefix = "job:"
)

// The named counts a part carries beside its value.
const (
	CountWithPRs   = "with_prs"
	CountCancelled = "cancelled"
	CountSuccess   = "success"
	CountFailure   = "failure"
	CountPending   = "pending"
	CountRejected  = "rejected"
	CountReverts   = "reverts"
)

// partsByDay is parts by the UTC day each is of, YYYY-MM-DD.
func partsByDay(parts []dayparts.Part) map[string][]dayparts.Part {
	byDay := map[string][]dayparts.Part{}
	for _, part := range parts {
		key := utcDay(part.Day)
		byDay[key] = append(byDay[key], part)
	}
	return byDay
}
