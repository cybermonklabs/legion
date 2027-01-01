package delivery

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func readAll(ctx context.Context, q store.Queryer, reads ...func(ctx context.Context) error) error {
	if _, pooled := q.(*store.Pool); pooled {
		return poolguard.ReadSideBySide(ctx, reads...)
	}
	for _, read := range reads {
		if err := read(ctx); err != nil {
			return err
		}
	}
	return nil
}

type MergedRows struct {
	PullRequests []DeliveryPullRequest
	ApplyRuns    []DeliveryRun
	ApplyJobs    map[int64][]DeliveryRunJob
}

// ReadWindowRows reads the pull requests that merged in the window and the deploy runs on main from its start on. With
// deploys set it also reads the deploy runs that started in the window, and as Earlier the pull requests that those
// shipped and that merged before it.
//
// The offset in the statement for Earlier makes Postgres look up the pull requests of each deploy. It has no statistics
// of lower(repo), so it expects few pull requests of one repository, and could look up the deploy of every pull request
// instead.
func ReadWindowRows(ctx context.Context, pool *store.Pool, settings DeliverySettings, from, to time.Time, failedJobs, deploys bool) (MergedRows, Deploys, error) {
	var rows MergedRows
	var window Deploys
	err := poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) (err error) {
			rows.PullRequests, err = ListPullRequestsInWindow(ctx, pool, from, to)
			return err
		},
		func(ctx context.Context) error {
			applies, started, err := readWindowRuns(ctx, pool, settings, from, to, failedJobs, deploys)
			rows.ApplyRuns, rows.ApplyJobs = applies.Runs, applies.Jobs
			if err != nil || !deploys {
				return err
			}
			window, err = deploysOf(ctx, pool, settings, from, started)
			return err
		})
	if err != nil {
		return MergedRows{}, Deploys{}, err
	}
	return rows, window, nil
}

func readWindowRuns(ctx context.Context, pool *store.Pool, settings DeliverySettings, from, to time.Time, failedJobs, deploys bool) (applies, started RunsWithJobs, err error) {
	production := settings.Production()
	listed, err := listWindowRuns(ctx, pool, settings.DeployRepo, production, from, to, deploys)
	if err != nil {
		return RunsWithJobs{}, RunsWithJobs{}, err
	}
	names := production.JudgedJobNames()
	var named, failed map[int64][]DeliveryRunJob
	reads := []func(ctx context.Context) error{func(ctx context.Context) (err error) {
		named, err = ListRunJobsForRuns(ctx, pool, settings.DeployRepo, listed.ids, names)
		return err
	}}
	if failedJobs {
		applyIDs := runIDsOf(listed.apply)
		reads = append(reads, func(ctx context.Context) (err error) {
			failed, err = listRunJobsFailedForRuns(ctx, pool, settings.DeployRepo, applyIDs, names)
			return err
		})
	}
	if err := poolguard.ReadSideBySide(ctx, reads...); err != nil {
		return RunsWithJobs{}, RunsWithJobs{}, err
	}
	return RunsWithJobs{Runs: listed.apply, Jobs: namedAndFailedJobs(listed.apply, named, failed)},
		RunsWithJobs{Runs: listed.started, Jobs: namedAndFailedJobs(listed.started, named, nil)}, nil
}

type Deploys struct {
	Started RunsWithJobs
	Applies []Apply
	Earlier []DeliveryPullRequest
}

func deploysOf(ctx context.Context, q store.Queryer, settings DeliverySettings, from time.Time, started RunsWithJobs) (Deploys, error) {
	deploys := Deploys{Started: started, Applies: ProductionApplies(started.Runs, started.Jobs, settings.Production()).Applies}
	if len(deploys.Applies) == 0 {
		return deploys, nil
	}
	runIDs := make([]int64, len(deploys.Applies))
	for i, apply := range deploys.Applies {
		runIDs[i] = apply.RunID
	}
	rows, err := q.Query(ctx, `
		select `+PullRequestColumns+`, `+pullRequestShipColumns+`
		`+earlierPullRequests("$1", "$2", "$3")+`
		order by merged_at, (repo || '#' || number) collate "C"
		limit $4
	`, settings.DeployRepo, runIDs, from, maxPullRequestsPerWindow)
	if deploys.Earlier, err = scanPullRequests(rows, err); err != nil {
		return Deploys{}, err
	}
	return deploys, nil
}

func earlierPullRequests(repo, runIDs, before string) string {
	return `from (
			select deploy.id as ship_deploy, deploy.run_id as ship_run, deploy.deployed_at as ship_at
			from unnest(` + runIDs + `::bigint[]) as window_run(run_id)
			join deploys deploy on deploy.source = 'delivery_run' and deploy.run_id = window_run.run_id
		) ship
		cross join lateral (
			select ` + PullRequestColumns + `
			from delivery_pull_requests where deploy_id = ship.ship_deploy offset 0
		) delivery_pull_requests
		where lower(repo) = lower(` + repo + `) and merged_at < ` + before
}

func (d Deploys) ShippedBy(window []DeliveryPullRequest) map[int64][]*DeliveryPullRequest {
	deploys := make(map[int64]bool, len(d.Applies))
	for _, apply := range d.Applies {
		deploys[apply.RunID] = true
	}
	shipped := map[int64][]*DeliveryPullRequest{}
	for _, prs := range [][]DeliveryPullRequest{window, d.Earlier} {
		for i := range prs {
			if deploy := prs[i].Deploy; deploy != nil && deploy.RunID != nil && deploys[*deploy.RunID] {
				shipped[*deploy.RunID] = append(shipped[*deploy.RunID], &prs[i])
			}
		}
	}
	return shipped
}

type CIRows struct {
	Checks, Deploys RunsWithJobs
}

func ReadCIRows(ctx context.Context, q store.Queryer, deployRepo string, from, to time.Time, deployJobNames []string) (CIRows, error) {
	var rows CIRows
	err := readAll(ctx, q,
		func(ctx context.Context) (err error) {
			rows.Checks, err = listRunsWithEveryJobStartedIn(ctx, q, deployRepo, DeliveryRunKindPRChecks, "", "pull_request", from, to)
			return err
		},
		func(ctx context.Context) (err error) {
			rows.Deploys, err = listRunsWithJobsStartedIn(ctx, q, deployRepo, DeliveryRunKindDeploy, "main", "push", from, to, deployJobNames)
			return err
		})
	if err != nil {
		return CIRows{}, err
	}
	return rows, nil
}
