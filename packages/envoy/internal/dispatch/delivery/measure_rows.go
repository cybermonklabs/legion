package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// MergedRows is the timeline's rows of one window.
type MergedRows struct {
	PullRequests []DeliveryPullRequest
	ApplyRuns    []DeliveryRun
	ApplyJobs    map[int64][]DeliveryRunJob
}

// ApplyRows is the apply runs and their jobs read once from a moment on (ReadApplyRows).
type ApplyRows struct {
	from time.Time
	Runs []DeliveryRun
	Jobs map[int64][]DeliveryRunJob
}

func (r ApplyRows) ReachedBound() bool { return len(r.Runs) >= maxRunsPerWindow }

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
