package deliverystore

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const earlierPullRequestsBeforeRuns = `from (select a.number as shipped, deploy.id as ship_deploy, deploy.run_id as ship_run, deploy.deployed_at as ship_at from unnest(`
const earlierPullRequestsBeforeRepo = `::bigint[]) as window_run(run_id) join deploys deploy on deploy.source = 'delivery_run' and deploy.run_id = window_run.run_id join pull_request_deploys a on a.deploy_id = deploy.id and a.repo = lower(`
const earlierPullRequestsBetweenRepos = `)) ship join delivery_pull_requests on lower(repo) = lower(`
const earlierPullRequestsBeforeDate = `) and number = ship.shipped where merged_at < `
const earlierPullRequestsWindow = earlierPullRequestsBeforeRuns + `$2` + earlierPullRequestsBeforeRepo + `$1` + earlierPullRequestsBetweenRepos + `$1` + earlierPullRequestsBeforeDate + `$3`
const earlierPullRequestsDays = earlierPullRequestsBeforeRuns + `array(select r.run_id from unnest($3::bigint[], $4::bigint[]) as r(i, run_id) where r.i = d.i)` + earlierPullRequestsBeforeRepo + `$1` + earlierPullRequestsBetweenRepos + `$1` + earlierPullRequestsBeforeDate + `d.before_at`

var pullRequestsInWindow = store.NewStatement("delivery.pullRequestsInWindow", `select `+PullRequestColumns+`, `+pullRequestShipColumns+` from delivery_pull_requests `+pullRequestShipJoin+` where merged_at >= $1 and merged_at < $2 order by merged_at, (repo || '#' || number) collate "C" limit $3`, store.Read)
var pullRequestsMergedBefore = store.NewStatement("delivery.pullRequestsMergedBefore", `select `+PullRequestColumns+`, `+pullRequestShipColumns+` from delivery_pull_requests `+pullRequestShipJoin+` where merged_at < $1 order by merged_at, (repo || '#' || number) collate "C"`, store.Read)
var pullRequestsWaitingAt = store.NewStatement("delivery.pullRequestsWaitingAt", `select `+PullRequestColumns+`, `+pullRequestShipColumns+` from delivery_pull_requests pr `+pullRequestShipJoinPR+` where lower(pr.repo) = lower($1) and pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2) order by pr.merged_at, (pr.repo || '#' || pr.number) collate "C" limit $3`, store.Read)
var earlierPullRequestsRead = store.NewStatement("delivery.earlierPullRequests", `select `+PullRequestColumns+`, `+pullRequestShipColumns+` `+earlierPullRequestsWindow+` order by merged_at, (repo || '#' || number) collate "C" limit $4`, store.Read)
var pullRequestsInWindows = store.NewStatement("delivery.pullRequestsInWindows", `select p.*, d.i from unnest($1::timestamptz[], $2::timestamptz[]) with ordinality as d(from_at, to_at, i) cross join lateral (select `+PullRequestColumns+`, `+pullRequestShipColumns+` from delivery_pull_requests `+pullRequestShipJoin+` where merged_at >= d.from_at and merged_at < d.to_at limit $3) p order by d.i, p.merged_at, (p.repo || '#' || p.number) collate "C"`, store.Read)
var runsStartedOnDays = store.NewStatement("delivery.runsStartedOnDays", `select `+RunColumns+`, d.i from unnest($3::timestamptz[], $4::timestamptz[]) with ordinality as d(from_at, to_at, i) cross join lateral (select `+RunColumns+` from delivery_runs where repo = $1 and kind = $2 and started_at >= d.from_at and started_at < d.to_at and ($5 = '' or head_branch = $5) and ($6 = '' or event = $6) limit $7) r order by d.i, r.started_at, r.run_id`, store.Read)
var earlierPullRequestsOnDays = store.NewStatement("delivery.earlierPullRequestsOnDays", `select p.*, d.i from unnest($2::timestamptz[]) with ordinality as d(before_at, i) cross join lateral (select `+PullRequestColumns+`, `+pullRequestShipColumns+` `+earlierPullRequestsDays+` limit $5) p order by d.i, p.merged_at, (p.repo || '#' || p.number) collate "C"`, store.Read)

const daysRunsListed = `select listed.run_id, d.i::integer as day, listed.applies from unnest($2::timestamptz[], $3::timestamptz[]) with ordinality as d(from_at, to_at, i) cross join lateral (
	(select r.run_id, true as applies from delivery_runs r where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and ` + daysApplyRunsCreated + ` limit $6)
	union all (select r.run_id, false as applies from delivery_runs r where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and r.started_at >= d.from_at and r.started_at < d.to_at limit $6)) as listed`

var DaysRuns = store.NewStatement("delivery.daysRuns", `with listed_runs as materialized (`+daysRunsListed+`) select `+RunColumns+`, l.apply_days, l.started_days from delivery_runs r join (select run_id as listed_id, array_agg(day) filter (where applies) as apply_days, array_agg(day) filter (where not applies) as started_days from listed_runs group by run_id) l on l.listed_id = r.run_id where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' order by `+runCreatedAt+`, r.run_id`, store.Read)

func collectShipped(rows pgx.Rows, err error) ([]deliverydata.DeliveryPullRequest, error) {
	if err != nil {
		return nil, err
	}
	prs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.DeliveryPullRequest, error) {
		return scanShippedPullRequest(row)
	})
	if prs == nil && err == nil {
		prs = []deliverydata.DeliveryPullRequest{}
	}
	return prs, err
}

func ListPullRequestsInWindow(ctx context.Context, db store.Queryer, from, to time.Time) ([]deliverydata.DeliveryPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryPullRequest, error) {
		return collectShipped(pullRequestsInWindow.Query(ctx, tx, from, to, MaxPullRequestsPerWindow))
	})
}

func ListPullRequestsMergedBefore(ctx context.Context, db *store.Pool, to time.Time) ([]deliverydata.DeliveryPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryPullRequest, error) {
		return collectShipped(pullRequestsMergedBefore.Query(ctx, tx, to))
	})
}

func ListPullRequestsWaitingAt(ctx context.Context, db *store.Pool, repo string, at time.Time) ([]deliverydata.DeliveryPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryPullRequest, error) {
		return collectShipped(pullRequestsWaitingAt.Query(ctx, tx, repo, at, MaxPullRequestsPerWindow))
	})
}

func EarlierPullRequests(ctx context.Context, db store.Queryer, repo string, runIDs []int64, from time.Time) ([]deliverydata.DeliveryPullRequest, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryPullRequest, error) {
		return collectShipped(earlierPullRequestsRead.Query(ctx, tx, repo, runIDs, from, MaxPullRequestsPerWindow))
	})
}

type pullRequestWindows struct {
	listed  [][]deliverydata.DeliveryPullRequest
	refused []*deliverydata.RefusedWindow
}

func boundedPullRequests(windows int, refusal func(int) *deliverydata.RefusedWindow, rows pgx.Rows, err error) (pullRequestWindows, error) {
	if err != nil {
		return pullRequestWindows{}, err
	}
	read := pullRequestWindows{listed: make([][]deliverydata.DeliveryPullRequest, windows), refused: make([]*deliverydata.RefusedWindow, windows)}
	for i := range read.listed {
		read.listed[i] = []deliverydata.DeliveryPullRequest{}
	}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var window int
		pr, err := scanShippedPullRequest(row, &window)
		if err != nil {
			return struct{}{}, err
		}
		w := window - 1
		if len(read.listed[w]) == MaxPullRequestsPerWindow {
			read.refused[w], read.listed[w] = refusal(w), []deliverydata.DeliveryPullRequest{}
		} else {
			read.listed[w] = append(read.listed[w], pr)
		}
		return struct{}{}, nil
	})
	return read, err
}

func ListPullRequestsInWindows(ctx context.Context, db store.Queryer, from, to []time.Time) ([][]deliverydata.DeliveryPullRequest, []*deliverydata.RefusedWindow, error) {
	if len(from) == 0 {
		return [][]deliverydata.DeliveryPullRequest{}, []*deliverydata.RefusedWindow{}, nil
	}
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (pullRequestWindows, error) {
		rows, err := pullRequestsInWindows.Query(ctx, tx, from, to, MaxPullRequestsPerWindow+1)
		return boundedPullRequests(len(from), func(w int) *deliverydata.RefusedWindow {
			return &deliverydata.RefusedWindow{From: from[w], To: to[w], Bound: MaxPullRequestsPerWindow}
		}, rows, err)
	})
	if err != nil {
		return nil, nil, err
	}
	return read.listed, read.refused, nil
}

func ListEarlierPullRequests(ctx context.Context, db store.Queryer, repo string, before []time.Time, applies [][]deliverydata.Apply) ([][]deliverydata.DeliveryPullRequest, []*deliverydata.RefusedWindow, error) {
	var days, ids []int64
	for k := range before {
		for _, apply := range applies[k] {
			days, ids = append(days, int64(k+1)), append(ids, apply.RunID)
		}
	}
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (pullRequestWindows, error) {
		rows, err := earlierPullRequestsOnDays.Query(ctx, tx, repo, before, days, ids, MaxPullRequestsPerWindow+1)
		return boundedPullRequests(len(before), func(k int) *deliverydata.RefusedWindow {
			return &deliverydata.RefusedWindow{To: before[k], Repo: repo, Bound: MaxPullRequestsPerWindow, Rows: deliverydata.RefusedEarlierPullRequests}
		}, rows, err)
	})
	if err != nil {
		return nil, nil, err
	}
	return read.listed, read.refused, nil
}

func ListRunsStartedOnDays(ctx context.Context, db store.Queryer, repo string, kind deliverydata.DeliveryRunKind, branch, event string, from, to []time.Time) ([][]deliverydata.DeliveryRun, []*deliverydata.RefusedWindow, error) {
	type result struct {
		listed  [][]deliverydata.DeliveryRun
		refused []*deliverydata.RefusedWindow
	}
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		read := result{listed: make([][]deliverydata.DeliveryRun, len(from)), refused: make([]*deliverydata.RefusedWindow, len(from))}
		for i := range read.listed {
			read.listed[i] = []deliverydata.DeliveryRun{}
		}
		if len(from) == 0 {
			return read, nil
		}
		rows, err := runsStartedOnDays.Query(ctx, tx, repo, string(kind), from, to, branch, event, MaxRunsPerWindow+1)
		if err != nil {
			return result{}, err
		}
		what := deliverydata.RefusedDeployRuns
		if kind == deliverydata.DeliveryRunKindPRChecks {
			what = deliverydata.RefusedPRChecksRuns
		}
		_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
			var window int
			run, err := scanRun(row, &window)
			if err != nil {
				return struct{}{}, err
			}
			w := window - 1
			if len(read.listed[w]) == MaxRunsPerWindow {
				read.listed[w] = []deliverydata.DeliveryRun{}
				read.refused[w] = &deliverydata.RefusedWindow{From: from[w], To: to[w], Repo: repo, Bound: MaxRunsPerWindow, Rows: what}
			} else {
				read.listed[w] = append(read.listed[w], run)
			}
			return struct{}{}, nil
		})
		return read, err
	})
	if err != nil {
		return nil, nil, err
	}
	return read.listed, read.refused, nil
}

type DayRunMembership struct{ Apply, Started []int32 }
type DayRuns struct {
	Runs       []deliverydata.DeliveryRun
	Membership []DayRunMembership
}

func ReadDaysRuns(ctx context.Context, db *store.Pool, repo string, from, to []time.Time, production deliverydata.Production) (DayRuns, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (DayRuns, error) {
		rows, err := DaysRuns.Query(ctx, tx, repo, from, to, production.JobNames, production.ApplyStep, MaxRunsPerWindow+1)
		if err != nil {
			return DayRuns{}, err
		}
		read := DayRuns{Runs: []deliverydata.DeliveryRun{}}
		_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
			var days DayRunMembership
			run, err := scanRun(row, &days.Apply, &days.Started)
			if err != nil {
				return struct{}{}, err
			}
			read.Runs = append(read.Runs, run)
			read.Membership = append(read.Membership, days)
			return struct{}{}, nil
		})
		return read, err
	})
}

func RefuseDayRuns(read DayRuns, repo string, from, to []time.Time) ([]deliverydata.DeliveryRun, []*deliverydata.RefusedWindow) {
	applyCounts, startedCounts := make([]int, len(from)), make([]int, len(from))
	for _, days := range read.Membership {
		for _, day := range days.Apply {
			applyCounts[day-1]++
		}
		for _, day := range days.Started {
			startedCounts[day-1]++
		}
	}
	refused := make([]*deliverydata.RefusedWindow, len(from))
	anyRefused := false
	for i := range from {
		var what deliverydata.RefusedRows
		switch {
		case startedCounts[i] > MaxRunsPerWindow:
			what = deliverydata.RefusedDeployRuns
		case applyCounts[i] > MaxRunsPerWindow:
			what = deliverydata.RefusedApplyRuns
		default:
			continue
		}
		refused[i] = &deliverydata.RefusedWindow{From: from[i], To: to[i], Repo: repo, Bound: MaxRunsPerWindow, Rows: what}
		anyRefused = true
	}
	if !anyRefused {
		return read.Runs, refused
	}
	answered := func(day int32) bool { return refused[day-1] == nil }
	kept := read.Runs[:0]
	for i, days := range read.Membership {
		if slices.ContainsFunc(days.Apply, answered) || slices.ContainsFunc(days.Started, answered) {
			kept = append(kept, read.Runs[i])
		}
	}
	clear(read.Runs[len(kept):])
	return kept, refused
}
