package delivery

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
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

func ReadMergedRows(ctx context.Context, q store.Queryer, settings DeliverySettings, from, to time.Time) (MergedRows, error) {
	var rows MergedRows
	err := readAll(ctx, q,
		func(ctx context.Context) (err error) {
			rows.PullRequests, err = ListPullRequestsInWindow(ctx, q, from, to)
			return err
		},
		func(ctx context.Context) error {
			applies, err := ReadApplyRows(ctx, q, settings, from)
			rows.ApplyRuns, rows.ApplyJobs = applies.Runs, applies.Jobs
			return err
		})
	if err != nil {
		return MergedRows{}, err
	}
	return rows, nil
}

type ApplyRows struct {
	from    time.Time
	windows map[int64]bool
	Runs    []DeliveryRun
	Jobs    map[int64][]DeliveryRunJob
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

func ReadWindowRows(ctx context.Context, q store.Queryer, settings DeliverySettings, from, to time.Time, failedJobs, deploys bool) (MergedRows, Deploys, error) {
	var rows MergedRows
	var window Deploys
	err := readAll(ctx, q,
		func(ctx context.Context) (err error) {
			rows.PullRequests, err = ListPullRequestsInWindow(ctx, q, from, to)
			return err
		},
		func(ctx context.Context) error {
			applies, started, err := readWindowRuns(ctx, q, settings, from, to, failedJobs, deploys)
			rows.ApplyRuns, rows.ApplyJobs = applies.Runs, applies.Jobs
			if err != nil || !deploys {
				return err
			}
			window, err = deploysOf(ctx, q, settings, from, started)
			return err
		})
	if err != nil {
		return MergedRows{}, Deploys{}, err
	}
	return rows, window, nil
}

func readWindowRuns(ctx context.Context, q store.Queryer, settings DeliverySettings, from, to time.Time, failedJobs, deploys bool) (applies, started RunsWithJobs, err error) {
	production := settings.Production()
	listed, err := listWindowRuns(ctx, q, settings.DeployRepo, production, from, to, deploys)
	if err != nil {
		return RunsWithJobs{}, RunsWithJobs{}, err
	}
	names := production.JudgedJobNames()
	var named, failed map[int64][]DeliveryRunJob
	reads := []func(ctx context.Context) error{func(ctx context.Context) (err error) {
		named, err = ListRunJobsForRuns(ctx, q, settings.DeployRepo, listed.ids, names)
		return err
	}}
	if failedJobs {
		applyIDs := runIDsOf(listed.apply)
		reads = append(reads, func(ctx context.Context) (err error) {
			failed, err = listRunJobsFailedForRuns(ctx, q, settings.DeployRepo, applyIDs, names)
			return err
		})
	}
	if err := readAll(ctx, q, reads...); err != nil {
		return RunsWithJobs{}, RunsWithJobs{}, err
	}
	return RunsWithJobs{Runs: listed.apply, Jobs: namedAndFailedJobs(listed.apply, named, failed)},
		RunsWithJobs{Runs: listed.started, Jobs: namedAndFailedJobs(listed.started, named, nil)}, nil
}

func (a ApplyRows) Since(from time.Time) (ApplyRows, error) {
	if from.Before(a.from) {
		return ApplyRows{}, fmt.Errorf("apply rows read from %s hold no run of a window from %s", a.from.Format(time.RFC3339), from.Format(time.RFC3339))
	}
	var windows map[int64]bool
	if a.windows != nil {
		fromUnix := from.Unix()
		if !a.windows[fromUnix] {
			return ApplyRows{}, fmt.Errorf("apply rows read of %d days' windows hold no window from %s", len(a.windows), from.Format(time.RFC3339))
		}
		windows = make(map[int64]bool)
		for day, answered := range a.windows {
			if day >= fromUnix {
				windows[day] = answered
			}
		}
	}
	rows := ApplyRows{from: from, windows: windows, Runs: []DeliveryRun{}, Jobs: map[int64][]DeliveryRunJob{}}
	for _, run := range a.Runs {
		if run.Created().Before(from) {
			continue
		}
		rows.Runs = append(rows.Runs, run)
		if jobs, held := a.Jobs[run.RunID]; held {
			rows.Jobs[run.RunID] = jobs
		}
	}
	return rows, nil
}

type HistoryRows struct {
	PullRequests []DeliveryPullRequest
	Deploys      map[string]RunsWithJobs
}

func ReadHistoryRows(ctx context.Context, pool *store.Pool, deployRepos []string, names []string, to time.Time) (HistoryRows, error) {
	rows := HistoryRows{Deploys: make(map[string]RunsWithJobs, len(deployRepos))}
	deploys := make([]RunsWithJobs, len(deployRepos))
	reads := []func(context.Context) error{func(ctx context.Context) (err error) {
		rows.PullRequests, err = listPullRequestsMergedBefore(ctx, pool, to)
		return err
	}}
	for i, repo := range deployRepos {
		reads = append(reads,
			func(ctx context.Context) (err error) {
				deploys[i].Runs, err = listDeployRunsOnMain(ctx, pool, repo)
				return err
			},
			func(ctx context.Context) (err error) {
				deploys[i].Jobs, err = listDeployRunJobsOnMain(ctx, pool, repo, names)
				return err
			})
	}
	if err := poolguard.ReadSideBySide(ctx, reads...); err != nil {
		return HistoryRows{}, err
	}
	for i, repo := range deployRepos {
		rows.Deploys[repo] = deploys[i]
	}
	return rows, nil
}

type Deploys struct {
	Started RunsWithJobs
	Applies []Apply
	Earlier []DeliveryPullRequest
}

func ReadDeploys(ctx context.Context, q store.Queryer, settings DeliverySettings, from, to time.Time) (Deploys, error) {
	started, err := listRunsWithJobsStartedIn(ctx, q, settings.DeployRepo, DeliveryRunKindDeploy, "main", "", from, to, settings.Production().JudgedJobNames())
	if err != nil {
		return Deploys{}, err
	}
	return deploysOf(ctx, q, settings, from, started)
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
		`+earlierPullRequests("$1", "$2", "$2", "$3")+`
		order by merged_at, (repo || '#' || number) collate "C"
		limit $4
	`, settings.DeployRepo, runIDs, from, maxPullRequestsPerWindow)
	if deploys.Earlier, err = scanPullRequests(rows, err); err != nil {
		return Deploys{}, err
	}
	return deploys, nil
}

// earlierPullRequests reads the pull requests that runIDs shipped. everyRunID holds the runs of the whole statement.
//
// The offset makes Postgres look up the pull requests of each deploy. It has no statistics of lower(repo), so it expects
// few pull requests of one repository, and could look up the deploy of every pull request instead.
func earlierPullRequests(repo, runIDs, everyRunID, before string) string {
	shippedBy := func(runIDs string) string {
		return `from (
			select deploy.id as ship_deploy, deploy.run_id as ship_run, deploy.deployed_at as ship_at, deploy.repo as ship_repo
			from unnest(` + runIDs + `::bigint[]) as window_run(run_id)
			join deploys deploy on deploy.source = 'delivery_run' and deploy.run_id = window_run.run_id
		) ship
		cross join lateral (
			select ` + PullRequestColumns + `
			from delivery_pull_requests where deploy_id = ship.ship_deploy offset 0
		) delivery_pull_requests
		where lower(repo) = lower(` + repo + `)`
	}
	return shippedBy(runIDs) + ` and merged_at < ` + before + `
			and (` + pullRequestItemAdmissionPredicate("delivery_pull_requests.repo", "delivery_pull_requests.number",
		"select distinct repo, number "+shippedBy(everyRunID)) + `)`
}

func collectBoundedPullRequests(rows pgx.Rows, windows int, refusal func(window int) *RefusedWindow) ([][]DeliveryPullRequest, []*RefusedWindow, error) {
	defer rows.Close()
	listed, refused := make([][]DeliveryPullRequest, windows), make([]*RefusedWindow, windows)
	for i := range listed {
		listed[i] = []DeliveryPullRequest{}
	}
	for rows.Next() {
		var window int
		pr, err := scanShippedPullRequest(rows, &window)
		if err != nil {
			return nil, nil, err
		}
		if w := window - 1; len(listed[w]) == maxPullRequestsPerWindow {
			refused[w], listed[w] = refusal(w), []DeliveryPullRequest{}
		} else {
			listed[w] = append(listed[w], pr)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return listed, refused, nil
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

const prChecksEvent = "pull_request"

func ReadCIRows(ctx context.Context, q store.Queryer, deployRepo string, from, to time.Time, deployJobNames []string) (CIRows, error) {
	var rows CIRows
	err := readAll(ctx, q,
		func(ctx context.Context) (err error) {
			rows.Checks, err = listRunsWithEveryJobStartedIn(ctx, q, deployRepo, DeliveryRunKindPRChecks, "", prChecksEvent, from, to)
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

type RefusedRows string

const (
	RefusedPRChecksRuns        RefusedRows = "PR-checks runs"
	RefusedDeployRuns          RefusedRows = "deploy runs on main"
	RefusedApplyRuns           RefusedRows = "apply runs"
	RefusedEarlierPullRequests RefusedRows = "pull requests the day's deploys shipped"
)

type RefusedWindow struct {
	From, To time.Time
	Repo     string
	Bound    int
	Rows     RefusedRows
}

func (w RefusedWindow) Window() string {
	return fmt.Sprintf("[%s, %s)", w.From.Format(time.RFC3339Nano), w.To.Format(time.RFC3339Nano))
}

func (w RefusedWindow) String() string {
	what := "pull requests"
	when := "merged in " + w.Window()
	switch w.Rows {
	case RefusedPRChecksRuns, RefusedDeployRuns:
		what, when = string(w.Rows), "started in "+w.Window()
	case RefusedApplyRuns:
		what, when = string(w.Rows), "for "+w.Window()
	case RefusedEarlierPullRequests:
		when += " that the deploys started on the day from " + w.To.Format(time.RFC3339Nano) + " shipped"
	}
	if w.Repo != "" {
		what += " of " + w.Repo
	}
	return fmt.Sprintf("more than %d %s %s, the bound of a window's read", w.Bound, what, when)
}

const daysSideBySide = 4

func dayWindows(days []time.Time) (from, to []time.Time, err error) {
	from, to = make([]time.Time, len(days)), make([]time.Time, len(days))
	for i, day := range days {
		if i > 0 && day.Before(to[i-1]) {
			return nil, nil, fmt.Errorf("day %s follows day %s: each day's window [day, day+1) must start at or after the end of the previous day's window",
				day.Format(time.RFC3339), days[i-1].Format(time.RFC3339))
		}
		from[i], to[i] = day, day.AddDate(0, 0, 1)
	}
	return from, to, nil
}

func dayOf(from, to []time.Time, at time.Time) (int, bool) {
	i, _ := slices.BinarySearchFunc(from, at, func(start, at time.Time) int { return start.Compare(at) })
	if i < len(from) && from[i].Equal(at) {
		return i, true
	}
	if i > 0 && at.Before(to[i-1]) {
		return i - 1, true
	}
	return 0, false
}

func readEachDay(ctx context.Context, days int, read func(ctx context.Context, day int) error) error {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(daysSideBySide)
	for day := range days {
		readCtx, err := poolguard.ForConcurrentRead(groupCtx)
		if err != nil {
			_ = group.Wait()
			return err
		}
		group.Go(func() error { return read(readCtx, day) })
	}
	return group.Wait()
}

func ListPullRequestsOnDays(ctx context.Context, q store.Queryer, days []time.Time) ([][]DeliveryPullRequest, []*RefusedWindow, error) {
	from, to, err := dayWindows(days)
	if err != nil {
		return nil, nil, err
	}
	return listPullRequestsInWindows(ctx, q, from, to)
}

func listPullRequestsInWindows(ctx context.Context, q store.Queryer, from, to []time.Time) ([][]DeliveryPullRequest, []*RefusedWindow, error) {
	if len(from) == 0 {
		return [][]DeliveryPullRequest{}, []*RefusedWindow{}, nil
	}
	rows, err := q.Query(ctx, `
		select p.*, d.i
		from unnest($1::timestamptz[], $2::timestamptz[]) with ordinality as d(from_at, to_at, i)
		cross join lateral (
			select `+PullRequestColumns+`, `+pullRequestShipColumns+`
			from delivery_pull_requests `+pullRequestShipJoin("delivery_pull_requests")+`
			where merged_at >= d.from_at and merged_at < d.to_at
				and (`+pullRequestItemAdmissionPredicate("delivery_pull_requests.repo", "delivery_pull_requests.number",
		`select listed.repo, listed.number from unnest($1::timestamptz[], $2::timestamptz[]) as w(from_at, to_at)
			join delivery_pull_requests listed on listed.merged_at >= w.from_at and listed.merged_at < w.to_at`)+`)
			limit $3
		) p
		order by d.i, p.merged_at, (p.repo || '#' || p.number) collate "C"
	`, from, to, maxPullRequestsPerWindow+1)
	if err != nil {
		return nil, nil, err
	}
	return collectBoundedPullRequests(rows, len(from), func(w int) *RefusedWindow {
		return &RefusedWindow{From: from[w], To: to[w], Bound: maxPullRequestsPerWindow}
	})
}

func listRunsStartedOnDays(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, branch, event string, from, to []time.Time) ([][]DeliveryRun, []*RefusedWindow, error) {
	listed, refused := make([][]DeliveryRun, len(from)), make([]*RefusedWindow, len(from))
	for i := range listed {
		listed[i] = []DeliveryRun{}
	}
	if len(from) == 0 {
		return listed, refused, nil
	}
	rows, err := q.Query(ctx, `
		select `+RunColumns+`, d.i
		from unnest($3::timestamptz[], $4::timestamptz[]) with ordinality as d(from_at, to_at, i)
		cross join lateral (
			select `+RunColumns+`
			from delivery_runs
			where repo = $1 and kind = $2 and started_at >= d.from_at and started_at < d.to_at
				and ($5 = '' or head_branch = $5) and ($6 = '' or event = $6)
			limit $7
		) r
		order by d.i, r.started_at, r.run_id
	`, repo, string(kind), from, to, branch, event, maxRunsPerWindow+1)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	what := RefusedDeployRuns
	if kind == DeliveryRunKindPRChecks {
		what = RefusedPRChecksRuns
	}
	for rows.Next() {
		var window int
		run, err := scanRun(rows, &window)
		if err != nil {
			return nil, nil, err
		}
		if w := window - 1; len(listed[w]) == maxRunsPerWindow {
			listed[w] = []DeliveryRun{}
			refused[w] = &RefusedWindow{From: from[w], To: to[w], Repo: repo, Bound: maxRunsPerWindow, Rows: what}
		} else {
			listed[w] = append(listed[w], run)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return listed, refused, nil
}

var daysRunsQuery = `
		with listed_runs as materialized (` + daysRunsListed + `
		)
		select ` + RunColumns + `, l.apply_days, l.started_days
		from delivery_runs r
		join (
			select run_id as listed_id,
				array_agg(day) filter (where applies) as apply_days,
				array_agg(day) filter (where not applies) as started_days
			from listed_runs
			group by run_id
		) l on l.listed_id = r.run_id
		where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'
		order by ` + runCreatedAt + `, r.run_id`

var daysRunsListed = `
			select listed.run_id, d.i::integer as day, listed.applies
			from unnest($2::timestamptz[], $3::timestamptz[]) with ordinality as d(from_at, to_at, i)
			cross join lateral (
				(select r.run_id, true as applies from delivery_runs r
				where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and ` + applyRunsCreated("d.from_at", "d.to_at") + `
				limit $6)
				union all
				(select r.run_id, false as applies from delivery_runs r
				where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and r.started_at >= d.from_at and r.started_at < d.to_at
				limit $6)
			) as listed`

func collectDaysRuns(rows pgx.Rows, repo string, from, to []time.Time) ([]DeliveryRun, []*RefusedWindow, error) {
	defer rows.Close()
	type membership struct{ apply, started []int32 }
	var listedOn []membership
	runs := []DeliveryRun{}
	applyCounts, startedCounts := make([]int, len(from)), make([]int, len(from))
	for rows.Next() {
		var days membership
		run, err := scanRun(rows, &days.apply, &days.started)
		if err != nil {
			return nil, nil, err
		}
		runs, listedOn = append(runs, run), append(listedOn, days)
		for _, day := range days.apply {
			applyCounts[day-1]++
		}
		for _, day := range days.started {
			startedCounts[day-1]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	refused := make([]*RefusedWindow, len(from))
	anyRefused := false
	for i := range from {
		var what RefusedRows
		switch {
		case startedCounts[i] > maxRunsPerWindow:
			what = RefusedDeployRuns
		case applyCounts[i] > maxRunsPerWindow:
			what = RefusedApplyRuns
		default:
			continue
		}
		refused[i] = &RefusedWindow{From: from[i], To: to[i], Repo: repo, Bound: maxRunsPerWindow, Rows: what}
		anyRefused = true
	}
	if !anyRefused {
		return runs, refused, nil
	}
	answered := func(day int32) bool { return refused[day-1] == nil }
	kept := runs[:0]
	for i, days := range listedOn {
		if slices.ContainsFunc(days.apply, answered) || slices.ContainsFunc(days.started, answered) {
			kept = append(kept, runs[i])
		}
	}
	clear(runs[len(kept):])
	return kept, refused, nil
}

type DaysDeploys struct {
	Deploys []Deploys
	Refused []*RefusedWindow
	Applies ApplyRows
}

func ReadDaysDeploys(ctx context.Context, pool *store.Pool, settings DeliverySettings, days []time.Time, applies bool) (DaysDeploys, error) {
	from, to, err := dayWindows(days)
	if err != nil {
		return DaysDeploys{}, err
	}
	read := DaysDeploys{Deploys: make([]Deploys, len(days))}
	if len(days) == 0 {
		read.Refused = []*RefusedWindow{}
		return read, nil
	}
	repo, production := settings.DeployRepo, settings.Production()
	names := production.JudgedJobNames()
	var runs []DeliveryRun
	if applies {
		rows, err := pool.Query(ctx, daysRunsQuery, repo, from, to, production.JobNames, production.ApplyStep, maxRunsPerWindow+1)
		if err != nil {
			return DaysDeploys{}, fmt.Errorf("read the deploy runs of %d days: %w", len(days), err)
		}
		if runs, read.Refused, err = collectDaysRuns(rows, repo, from, to); err != nil {
			return DaysDeploys{}, fmt.Errorf("read the deploy runs of %d days: %w", len(days), err)
		}
	} else {
		started, refused, err := listRunsStartedOnDays(ctx, pool, repo, DeliveryRunKindDeploy, "main", "", from, to)
		if err != nil {
			return DaysDeploys{}, fmt.Errorf("read the deploy runs of %d days: %w", len(days), err)
		}
		read.Refused = refused
		runs = slices.Concat(started...)
	}
	ids := runIDsOf(runs)
	jobs, err := ListRunJobsForRuns(ctx, pool, repo, ids, names)
	if err != nil {
		return DaysDeploys{}, fmt.Errorf("read the production jobs of %d deploy runs: %w", len(ids), err)
	}
	if applies {
		read.Applies = ApplyRows{from: days[0], windows: make(map[int64]bool, len(days)), Runs: runs, Jobs: jobs}
		for i, day := range days {
			if read.Refused[i] == nil {
				read.Applies.windows[day.Unix()] = true
			}
		}
	}
	started := make([]RunsWithJobs, len(days))
	for i := range started {
		if read.Refused[i] == nil {
			started[i] = RunsWithJobs{Runs: []DeliveryRun{}, Jobs: map[int64][]DeliveryRunJob{}}
		}
	}
	for _, run := range runs {
		if i, held := dayOf(from, to, run.StartedAt); held && read.Refused[i] == nil {
			started[i].Runs = append(started[i].Runs, run)
			if own, named := jobs[run.RunID]; named {
				started[i].Jobs[run.RunID] = own
			}
		}
	}
	var shipping []int
	var before []time.Time
	var shipped [][]Apply
	for i := range days {
		if read.Refused[i] != nil {
			continue
		}
		slices.SortFunc(started[i].Runs, func(a, b DeliveryRun) int {
			return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.RunID, b.RunID))
		})
		read.Deploys[i] = Deploys{Started: started[i], Applies: ProductionApplies(started[i].Runs, started[i].Jobs, production).Applies}
		if len(read.Deploys[i].Applies) > 0 {
			shipping, before, shipped = append(shipping, i), append(before, from[i]), append(shipped, read.Deploys[i].Applies)
		}
	}
	if len(shipping) == 0 {
		return read, nil
	}
	prs, refused, err := listEarlierPullRequests(ctx, pool, repo, before, shipped)
	if err != nil {
		return DaysDeploys{}, fmt.Errorf("read the pull requests merged before %d days that their deploys shipped: %w", len(shipping), err)
	}
	for k, i := range shipping {
		if refused[k] != nil {
			read.Deploys[i], read.Refused[i] = Deploys{}, refused[k]
			delete(read.Applies.windows, days[i].Unix())
			continue
		}
		read.Deploys[i].Earlier = prs[k]
	}
	return read, nil
}

func listEarlierPullRequests(ctx context.Context, q store.Queryer, repo string, before []time.Time, applies [][]Apply) ([][]DeliveryPullRequest, []*RefusedWindow, error) {
	var days, runIDs []int64
	for k := range before {
		for _, apply := range applies[k] {
			days, runIDs = append(days, int64(k+1)), append(runIDs, apply.RunID)
		}
	}
	rows, err := q.Query(ctx, `
		select p.*, d.i
		from unnest($2::timestamptz[]) with ordinality as d(before_at, i)
		cross join lateral (
			select `+PullRequestColumns+`, `+pullRequestShipColumns+`
			`+earlierPullRequests("$1", "array(select r.run_id from unnest($3::bigint[], $4::bigint[]) as r(i, run_id) where r.i = d.i)", "$4", "d.before_at")+`
			limit $5
		) p
		order by d.i, p.merged_at, (p.repo || '#' || p.number) collate "C"
	`, repo, before, days, runIDs, maxPullRequestsPerWindow+1)
	if err != nil {
		return nil, nil, err
	}
	return collectBoundedPullRequests(rows, len(before), func(k int) *RefusedWindow {
		return &RefusedWindow{To: before[k], Repo: repo, Bound: maxPullRequestsPerWindow, Rows: RefusedEarlierPullRequests}
	})
}

type CIDay struct {
	CIRows
	Refused *RefusedWindow
}

func ReadCIDays(ctx context.Context, pool *store.Pool, deployRepo string, days []time.Time, deployJobNames []string) ([]CIDay, error) {
	from, to, err := dayWindows(days)
	if err != nil {
		return nil, err
	}
	read := make([]CIDay, len(days))
	if len(days) == 0 {
		return read, nil
	}
	var checks, pushes [][]DeliveryRun
	var checksRefused, pushesRefused []*RefusedWindow
	err = poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) (err error) {
			checks, checksRefused, err = listRunsStartedOnDays(ctx, pool, deployRepo, DeliveryRunKindPRChecks, "", prChecksEvent, from, to)
			return err
		},
		func(ctx context.Context) (err error) {
			pushes, pushesRefused, err = listRunsStartedOnDays(ctx, pool, deployRepo, DeliveryRunKindDeploy, "main", "push", from, to)
			return err
		})
	if err != nil {
		return nil, err
	}
	for day := range days {
		read[day].Refused = checksRefused[day]
		if read[day].Refused == nil {
			read[day].Refused = pushesRefused[day]
		}
	}
	err = poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) error {
			return readEachDay(ctx, len(days), func(ctx context.Context, day int) error {
				if read[day].Refused != nil {
					return nil
				}
				ids := runIDsOf(checks[day])
				jobs, err := listEveryRunJobForRuns(ctx, pool, deployRepo, ids)
				if err != nil {
					return err
				}
				read[day].Checks = RunsWithJobs{Runs: checks[day], Jobs: jobs}
				return nil
			})
		},
		func(ctx context.Context) error {
			var ids []int64
			for day, runs := range pushes {
				if read[day].Refused != nil {
					continue
				}
				for _, run := range runs {
					ids = append(ids, run.RunID)
				}
			}
			jobs, err := ListRunJobsForRuns(ctx, pool, deployRepo, ids, deployJobNames)
			if err != nil {
				return err
			}
			for day, runs := range pushes {
				if read[day].Refused != nil {
					continue
				}
				own := make(map[int64][]DeliveryRunJob, len(runs))
				for _, run := range runs {
					if held, named := jobs[run.RunID]; named {
						own[run.RunID] = held
					}
				}
				read[day].Deploys = RunsWithJobs{Runs: runs, Jobs: own}
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return read, nil
}
