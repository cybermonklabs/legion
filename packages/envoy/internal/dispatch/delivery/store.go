package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ErrNoSettings = errors.New("delivery settings are not configured")

func settingsRecord(s DeliverySettings) deliverystore.Settings {
	return deliverystore.Settings{DeployRepo: s.DeployRepo, DeployWorkflowPath: s.DeployWorkflowPath,
		ProductionJobNames: s.ProductionJobNames, ProductionApplyStepName: s.ProductionApplyStepName,
		PRChecksWorkflowPath: s.PRChecksWorkflowPath, PopulationAuthors: s.PopulationAuthors, ExcludedRepos: s.ExcludedRepos,
		StagingE2EJobName: s.StagingE2EJobName, StagingApplyJobName: s.StagingApplyJobName, PRChecksRollupJobName: s.PRChecksRollupJobName,
		LastEventAt: s.LastEventAt, LastReconcileAt: s.LastReconcileAt, LastError: s.LastError, UpdatedAt: s.UpdatedAt}
}

func settingsFromRecord(s deliverystore.Settings) (DeliverySettings, error) {
	settings := DeliverySettings{DeployRepo: s.DeployRepo, DeployWorkflowPath: s.DeployWorkflowPath,
		ProductionJobNames: s.ProductionJobNames, ProductionApplyStepName: s.ProductionApplyStepName,
		PRChecksWorkflowPath: s.PRChecksWorkflowPath, PopulationAuthors: s.PopulationAuthors, ExcludedRepos: s.ExcludedRepos,
		StagingE2EJobName: s.StagingE2EJobName, StagingApplyJobName: s.StagingApplyJobName, PRChecksRollupJobName: s.PRChecksRollupJobName,
		LastEventAt: s.LastEventAt, LastReconcileAt: s.LastReconcileAt, LastError: s.LastError, UpdatedAt: s.UpdatedAt}
	if err := json.Unmarshal(s.UpdatedBy, &settings.UpdatedBy); err != nil {
		return DeliverySettings{}, fmt.Errorf("decode delivery settings author: %w", err)
	}
	return settings, nil
}

func GetSettings(ctx context.Context, q store.Queryer) (DeliverySettings, error) {
	s, err := deliverystore.GetSettings(ctx, q)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeliverySettings{}, ErrNoSettings
	}
	if err != nil {
		return DeliverySettings{}, err
	}
	return settingsFromRecord(s)
}

func PutSettings(ctx context.Context, pool *store.Pool, settings DeliverySettings, actor model.Actor) (DeliverySettings, error) {
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return DeliverySettings{}, fmt.Errorf("encode delivery settings author: %w", err)
	}
	s := settingsRecord(settings)
	s.UpdatedBy = actorJSON
	s, err = deliverystore.PutSettings(ctx, pool, s)
	if err != nil {
		return DeliverySettings{}, err
	}
	return settingsFromRecord(s)
}

const previousRunsProgressMargin = reconcileOverlap

func previousRunsProgress(ctx context.Context, pool *store.Pool, kind deliverydata.DeliveryRunKind, repo, scope string, now time.Time) (time.Time, error) {
	through, saved, err := deliverystore.PreviousRunsProgress(ctx, pool, previousRunsStep(kind), scope)
	if err != nil {
		return time.Time{}, err
	}
	if !through.After(saved.Add(previousRunsProgressMargin)) {
		return time.Time{}, nil
	}
	floor, since := now.Add(-BackfillWindow), sinceThrough(through, now)
	if !since.After(floor) {
		return through, nil
	}
	replaced, err := deliverystore.PreviousRunsReplaced(ctx, pool, repo, kind, floor, since)
	if err != nil {
		return time.Time{}, err
	}
	if replaced {
		return time.Time{}, nil
	}
	return through, nil
}

type backfillProgress struct {
	through, beganAt time.Time
	found            bool
}

func readBackfillProgress(ctx context.Context, pool *store.Pool, step, scope string) (backfillProgress, error) {
	row, err := deliverystore.ReadBackfillProgress(ctx, pool, step, scope)
	return backfillProgress{through: row.Through, beganAt: row.BeganAt, found: row.Found}, err
}

func UpsertPullRequest(ctx context.Context, pool *store.Pool, pr deliverydata.DeliveryPullRequest) error {
	return appliedOnce(ctx, pool, effectPullRequest, func(db any) error {
		return deliverystore.Do(ctx, db, func(tx pgx.Tx) error { return upsertPullRequestRow(ctx, tx, pr, false, nil) })
	})
}

func upsertPullRequestRow(ctx context.Context, tx pgx.Tx, pr deliverydata.DeliveryPullRequest, stale bool, mergeEventAt *time.Time) error {
	return deliverystore.UpsertPullRequestRow(ctx, tx, pr, stale, mergeEventAt)
}

func UpsertRun(ctx context.Context, pool *store.Pool, run deliverydata.DeliveryRun) error {
	return appliedOnce(ctx, pool, effectRun, func(db any) error {
		return deliverystore.Do(ctx, db, func(tx pgx.Tx) error { return deliverystore.UpsertRun(ctx, tx, run) })
	})
}

type JobsListing struct {
	afterEnd bool
	short    bool
	attempt  *int
}

func ListedWhileRunning() JobsListing         { return JobsListing{} }
func ListedAfterEnd(attempt *int) JobsListing { return listedAfterEnd(attempt, true) }
func listedAfterEnd(attempt *int, whole bool) JobsListing {
	return JobsListing{afterEnd: true, short: !whole, attempt: attempt}
}

func UpsertRunJobs(ctx context.Context, pool *store.Pool, repo string, runID int64, attempt *int, jobs []deliverydata.DeliveryRunJob, listing JobsListing) error {
	complete := jobsComplete(jobs)
	final := listing.afterEnd && !listing.short && complete
	type foldedJob struct {
		name                                       string
		startedAt, completedAt                     *time.Time
		conclusion, applyStep, applyStepConclusion *string
	}
	index := make(map[string]int, len(jobs))
	folded := make([]foldedJob, 0, len(jobs))
	for _, job := range jobs {
		row := foldedJob{name: job.Name, startedAt: job.StartedAt, completedAt: job.CompletedAt, applyStep: job.ApplyStep}
		if job.Conclusion != nil {
			row.conclusion = new(string(*job.Conclusion))
		}
		if job.ApplyStepConclusion != nil {
			row.applyStepConclusion = new(string(*job.ApplyStepConclusion))
		}
		i, seen := index[job.Name]
		if !seen {
			index[job.Name] = len(folded)
			folded = append(folded, row)
			continue
		}
		if folded[i].completedAt == nil || row.completedAt != nil {
			folded[i] = row
		}
	}
	slices.SortFunc(folded, func(a, b foldedJob) int { return strings.Compare(a.name, b.name) })
	write := deliverystore.JobWrite{Names: make([]string, len(folded)), Started: make([]*time.Time, len(folded)), Completed: make([]*time.Time, len(folded)),
		Conclusions: make([]*string, len(folded)), Steps: make([]*string, len(folded)), StepConclusions: make([]*string, len(folded)),
		Complete: complete, Attempt: attempt, ListedAttempt: listing.attempt, Final: final}
	for i, row := range folded {
		write.Names[i], write.Started[i], write.Completed[i], write.Conclusions[i], write.Steps[i], write.StepConclusions[i] = row.name, row.startedAt, row.completedAt, row.conclusion, row.applyStep, row.applyStepConclusion
	}
	writeJobs := func(db any) error {
		return deliverystore.Do(ctx, db, func(tx pgx.Tx) error {
			found, current, proved, err := deliverystore.StoreRunJobs(ctx, tx, repo, runID, write)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("write the jobs of run %d of %s: %w", runID, repo, deliverystore.ErrRunGone)
			}
			if !current {
				return fmt.Errorf("write the jobs of attempt %s of run %d of %s: %w", attemptText(attempt), runID, repo, deliverystore.ErrRunAttemptMoved)
			}
			if final && proved {
				return deliverystore.RecordRunJobsDigest(ctx, tx, repo, runID)
			}
			return nil
		})
	}
	if !final {
		return appliedOnce(ctx, pool, effectRunJobs, writeJobs)
	}
	return appliedInTx(ctx, pool, effectRunJobs, writeJobs)
}

func attemptText(attempt *int) string {
	if attempt == nil {
		return "unknown"
	}
	return strconv.Itoa(*attempt)
}
func jobsComplete(jobs []deliverydata.DeliveryRunJob) bool {
	if len(jobs) == 0 {
		return false
	}
	for _, job := range jobs {
		if jobUnfinished(job) {
			return false
		}
	}
	return true
}
func jobUnfinished(job deliverydata.DeliveryRunJob) bool {
	return job.CompletedAt == nil && job.Conclusion == nil
}

func ListRunIDsSkippingJobs(ctx context.Context, pool *store.Pool, repo string, runs []FetchedRun) (map[int64]bool, error) {
	ids := make([]int64, 0, len(runs))
	attempts := make([]*int, 0, len(runs))
	for _, run := range runs {
		if run.CompletedAt != nil {
			ids, attempts = append(ids, run.RunID), append(attempts, run.RunAttempt)
		}
	}
	return deliverystore.RunIDsSkippingJobs(ctx, pool, repo, ids, attempts)
}

func namedAndFailedJobs(runs []deliverydata.DeliveryRun, named, failed map[int64][]deliverydata.DeliveryRunJob) map[int64][]deliverydata.DeliveryRunJob {
	jobs := make(map[int64][]deliverydata.DeliveryRunJob, len(runs))
	for _, run := range runs {
		own, failedOwn := named[run.RunID], failed[run.RunID]
		switch {
		case len(failedOwn) == 0 && len(own) == 0:
			continue
		case len(failedOwn) == 0:
			jobs[run.RunID] = own
		case len(own) == 0:
			jobs[run.RunID] = failedOwn
		default:
			both := slices.Concat(own, failedOwn)
			slices.SortFunc(both, deliverydata.CompareRunJobs)
			jobs[run.RunID] = both
		}
	}
	return jobs
}

func runIDsOf(runs []deliverydata.DeliveryRun) []int64 {
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.RunID
	}
	return ids
}

func listRunsWithJobsStartedIn(ctx context.Context, q store.Queryer, repo string, kind deliverydata.DeliveryRunKind, branch, event string, from, to time.Time, names []string) (deliverydata.RunsWithJobs, error) {
	return runsWithJobsStartedIn(ctx, q, repo, kind, branch, event, from, to, func(ids []int64) (map[int64][]deliverydata.DeliveryRunJob, error) {
		return deliverystore.ListRunJobsForRuns(ctx, q, repo, ids, names)
	})
}
func listRunsWithEveryJobStartedIn(ctx context.Context, q store.Queryer, repo string, kind deliverydata.DeliveryRunKind, branch, event string, from, to time.Time) (deliverydata.RunsWithJobs, error) {
	return runsWithJobsStartedIn(ctx, q, repo, kind, branch, event, from, to, func(ids []int64) (map[int64][]deliverydata.DeliveryRunJob, error) {
		return deliverystore.ListEveryRunJobForRuns(ctx, q, repo, ids)
	})
}
func runsWithJobsStartedIn(ctx context.Context, q store.Queryer, repo string, kind deliverydata.DeliveryRunKind, branch, event string, from, to time.Time, jobs func([]int64) (map[int64][]deliverydata.DeliveryRunJob, error)) (deliverydata.RunsWithJobs, error) {
	runs, err := deliverystore.ListRunsStartedIn(ctx, q, repo, kind, branch, event, from, to)
	if err != nil {
		return deliverydata.RunsWithJobs{}, err
	}
	byRun, err := jobs(runIDsOf(runs))
	if err != nil {
		return deliverydata.RunsWithJobs{}, err
	}
	return deliverydata.RunsWithJobs{Runs: runs, Jobs: byRun}, nil
}
