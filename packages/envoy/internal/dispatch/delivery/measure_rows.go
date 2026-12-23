package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// The rows the timeline reads for a window (ReadWindowRows): the pull requests merged in it and
// the deploy runs on main of the deploy repository with the jobs a deploy is judged by. No read
// decides by time which pull requests a deploy shipped: each pull request carries its stored
// deploy (pull_request_deploys).

// MergedRows is the timeline's rows of one window.
type MergedRows struct {
	// PullRequests is every population pull request merged in [from, to), as
	// ListPullRequestsInWindow lists them, each with the deploy attributed to it
	// (DeliveryPullRequest.Deploy).
	PullRequests []DeliveryPullRequest
	// ApplyRuns is the deploy runs on main of the deploy repository that GitHub created at or
	// after from, oldest creation first, not cut at to: every one created up to the first
	// completion of a successful production job among the runs created at or after to, with no
	// bound for a window ending at the present (windowApplyRunsCreated). ApplyJobs is their jobs:
	// the jobs a deploy is judged by (Production.JudgedJobNames), which judge each run as its
	// every job would, and with them, for the timeline, each of the run's jobs that failed. No
	// pull request's deploy is read from them: it is the stored attribution.
	ApplyRuns []DeliveryRun
	ApplyJobs map[int64][]DeliveryRunJob
}

// ApplyRows is the apply runs and their jobs read once from a moment on (ReadApplyRows).
type ApplyRows struct {
	from time.Time
	Runs []DeliveryRun
	Jobs map[int64][]DeliveryRunJob
}

// ReachedBound is whether the read of r's runs stopped at listRuns' bound (maxRunsPerWindow), so
// runs created after its last one may be missing: a reader that must see every run refuses such
// rows rather than answer for part of them.
func (r ApplyRows) ReachedBound() bool { return len(r.Runs) >= maxRunsPerWindow }

// ReadApplyRows reads the apply runs and their production jobs (the jobs a deploy is judged by)
// that GitHub created at or after from.
func ReadApplyRows(ctx context.Context, q store.Queryer, settings DeliverySettings, from time.Time) (ApplyRows, error) {
	runs, err := listRuns(ctx, q, settings.DeployRepo, DeliveryRunKindDeploy, "main", from)
	if err != nil {
		return ApplyRows{}, err
	}
	runIDs := make([]int64, len(runs))
	for i, run := range runs {
		runIDs[i] = run.RunID
	}
	jobs, err := ListRunJobsForRuns(ctx, q, settings.DeployRepo, runIDs, settings.Production().JudgedJobNames())
	if err != nil {
		return ApplyRows{}, err
	}
	return ApplyRows{from: from, Runs: runs, Jobs: jobs}, nil
}

// ReadWindowRows is the timeline's read of [from, to): MergedRows, with failedJobs each apply
// run's failed jobs beside its production jobs, which the timeline lists each deploy run with (its
// failed jobs and the job that failed first, FailedJobs and RootFailingJob, can be any job, and
// keep the failed ones alone). The apply runs stop at windowApplyRunsCreated's bound, and no pull
// request's deploy is read from them (DeliveryPullRequest.Deploy is the stored attribution). The
// pull requests are read side by side with the runs and their jobs.
func ReadWindowRows(ctx context.Context, pool *store.Pool, settings DeliverySettings, from, to time.Time, failedJobs bool) (MergedRows, error) {
	var rows MergedRows
	err := poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) (err error) {
			rows.PullRequests, err = ListPullRequestsInWindow(ctx, pool, from, to)
			return err
		},
		func(ctx context.Context) error {
			applies, err := readWindowRuns(ctx, pool, settings, from, to, failedJobs)
			rows.ApplyRuns, rows.ApplyJobs = applies.Runs, applies.Jobs
			return err
		})
	if err != nil {
		return MergedRows{}, err
	}
	return rows, nil
}

// readWindowRuns reads ReadWindowRows' apply runs, each with its production jobs, and with
// failedJobs its failed jobs too, in a read beside them.
func readWindowRuns(ctx context.Context, pool *store.Pool, settings DeliverySettings, from, to time.Time, failedJobs bool) (RunsWithJobs, error) {
	production := settings.Production()
	applies, err := listWindowRuns(ctx, pool, settings.DeployRepo, production, from, to)
	if err != nil {
		return RunsWithJobs{}, err
	}
	names := production.JudgedJobNames()
	ids := runIDsOf(applies)
	var named, failed map[int64][]DeliveryRunJob
	reads := []func(ctx context.Context) error{func(ctx context.Context) (err error) {
		named, err = ListRunJobsForRuns(ctx, pool, settings.DeployRepo, ids, names)
		return err
	}}
	if failedJobs {
		reads = append(reads, func(ctx context.Context) (err error) {
			failed, err = listRunJobsFailedForRuns(ctx, pool, settings.DeployRepo, ids, names)
			return err
		})
	}
	if err := poolguard.ReadSideBySide(ctx, reads...); err != nil {
		return RunsWithJobs{}, err
	}
	return RunsWithJobs{Runs: applies, Jobs: namedAndFailedJobs(applies, named, failed)}, nil
}
