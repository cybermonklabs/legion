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

// ReadMergedRows reads MergedRows for [from, to) in q: the pull requests, and every apply run
// followed by their production jobs, side by side on the pool (readAll).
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

// ApplyRows is MergedRows' apply runs and their jobs read once from a moment on (ReadApplyRows),
// for a reader of many windows that start at or after it, each of which takes its own part
// (Since). This avoids rereading the deploy runs from each day onward. ReadDaysDeploys instead
// uses the same upper bound for each day that the routes use for a window (windowApplyRunsCreated).
// It reads the apply runs in one statement. Only answered days can take their part (windows).
type ApplyRows struct {
	from    time.Time
	windows map[int64]bool
	Runs    []DeliveryRun
	Jobs    map[int64][]DeliveryRunJob
}

// ReachedBound is whether the read of r's runs stopped at listRuns' bound (maxRunsPerWindow), so
// runs created after its last one may be missing: a reader that must see every run refuses such
// rows rather than answer for part of them.
func (r ApplyRows) ReachedBound() bool { return len(r.Runs) >= maxRunsPerWindow }

// ReadApplyRows reads the apply runs and their production jobs (the jobs a deploy is judged by)
// of every window starting at or after from: MergedRows.ApplyRuns and ApplyJobs as ReadMergedRows
// reads them for a window from from.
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

// ReadWindowRows is a delivery route's read of [from, to): MergedRows, with failedJobs each apply
// run's failed jobs beside its production jobs, which the timeline lists each deploy run with (its
// failed jobs and the job that failed first, FailedJobs and RootFailingJob, can be any job, and
// keep the failed ones alone), and with deploys the window's Deploys, as ReadDeploys reads them.
// The two lists of runs are nearly one, the runs of the window, so they are read in one statement
// (listWindowRuns) and the production jobs of both in one more, where reading each list and its
// jobs apart read the window's production jobs twice, three times the window's for the measures
// of a compare range, whose apply runs reached to the present (dispatch://INFRA-2916, R8). The apply
// runs stop at windowApplyRunsCreated's bound, and no pull request's deploy is read from them
// (DeliveryPullRequest.Deploy is the stored attribution). The pull requests are read side by side
// with the runs and their jobs.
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

// Since is the apply rows of a window from from, taken from a, read from from or earlier: the runs
// GitHub created at or after from, oldest creation first, and their jobs, the rows ReadApplyRows
// reads itself from from. Rows a read of several days holds (DaysDeploys.Applies) answer only a
// window from an answered day: the runs of that day's window, which are every run its rows'
// answers read, and those of the later answered days' windows created after it.
// The part keeps only the answered days at or after from, so a later Since still requires an
// answered day. A part of ReadApplyRows has nil windows and answers any window at or after from.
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

// HistoryRows holds every population pull request merged before a moment, in
// ListPullRequestsInWindow's order. For each requested deploy repository it holds every deploy
// run on main, regardless of event, oldest start first and ties by run ID (listRunsStartedIn).
// It includes each run's jobs of the requested names in ListRunJobs' order.
// A caller can take each day's deploys, apply runs and push runs from this one read, without
// rereading the deploy runs from each day onward. It does not include PR-checks runs.
// Unlike a window read (maxPullRequestsPerWindow, maxRunsPerWindow), this read has no limit:
// a limit would silently omit part of the history.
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

// Deploys is the measures' deploys of a window: every deploy run on main of the deploy repository
// started in it, whatever its event, with the jobs it is judged by (Production.JudgedJobNames), the
// deploys among them, and Earlier, the deploy repository's pull requests merged before the window
// whose stored deploy is the deploy of one of them, whenever they merged (ReadDeploys). Whether a
// run reached production is decided on these runs and their jobs, so every run a window counts is
// judged.
type Deploys struct {
	Started RunsWithJobs
	Applies []Apply
	Earlier []DeliveryPullRequest
}

// ReadDeploys reads Deploys for [from, to) in q. Earlier is every population pull request of the
// deploy repository merged before from whose stored deploy (pull_request_deploys) is the deploy the
// timeline recorded of one of Applies (deploys, source delivery_run, by run id), each with that
// deploy, in ListPullRequestsInWindow's order, up to maxPullRequestsPerWindow, the oldest first
// (earlierPullRequests). It is read from those deploys, so no time decides which pull requests it
// holds: a pull request merged long before the window, ahead of deploys that succeeded before every
// one of Applies and do not hold it, is among them when one of Applies is its deploy. Nothing
// earlier is read where the window holds no deploy.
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
			select a.number as shipped, deploy.id as ship_deploy, deploy.run_id as ship_run, deploy.deployed_at as ship_at
			from unnest(` + runIDs + `::bigint[]) as window_run(run_id)
			join deploys deploy on deploy.source = 'delivery_run' and deploy.run_id = window_run.run_id
			join pull_request_deploys a on a.deploy_id = deploy.id and a.repo = lower(` + repo + `)
		) ship
		join delivery_pull_requests on repo = ` + repo + ` and number = ship.shipped
		where merged_at < ` + before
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

// ShippedBy is, for each of d.Applies that ships a pull request, the pull requests attributed to
// its deploy (DeliveryPullRequest.Deploy, the first deploy whose commit holds the merge), whenever
// they merged: those of window (the pull requests ReadWindowRows or ListPullRequestsInWindow reads
// of d's window) and those merged before it, of d.Earlier, each list in that order. A deploy is one
// with pull requests when it ships one, whenever the pull request merged: the deploy-frequency
// measure's with_prs (measures.Run.ShippedPRs) uses this rule on the delivery routes. The pointers
// are into window and d.Earlier.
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

// CIRows is the CI measures' runs of a window, each read by start over the window: the PR-checks
// workflow's pull_request runs with every job, which their job timings and failing jobs read
// whatever the names, and the deploy workflow's push runs on main with the jobs the deploy cards
// follow and no other.
type CIRows struct {
	Checks, Deploys RunsWithJobs
}

// ReadCIRows reads CIRows for [from, to) of the deploy repository in q, the two reads side by side
// on the pool (readAll); deployJobNames is every job name the deploy cards follow.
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

// RefusedRows identifies the rows that exceeded a window's bound. Its zero value denotes pull
// requests merged in the window.
type RefusedRows string

const (
	RefusedPRChecksRuns RefusedRows = "PR-checks runs"
	RefusedDeployRuns   RefusedRows = "deploy runs on main"
	RefusedApplyRuns    RefusedRows = "apply runs"
	// RefusedEarlierPullRequests is a day's Deploys.Earlier: the pull requests merged in the
	// window, which runs from the zero time to the day's start, that the deploys started on the
	// day shipped.
	RefusedEarlierPullRequests RefusedRows = "pull requests the day's deploys shipped"
)

// RefusedWindow holds more than Bound rows of the kind named by Rows for [From, To).
// Repo is the deploy repository, or empty for pull requests across repositories
// (ListPullRequestsOnDays). The read answers no rows for the refused window.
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

// ListPullRequestsOnDays lists, for each of days, what ListPullRequestsInWindow lists of its
// window, in one statement, and answers, index-aligned with days too, the refusal of each day whose
// window holds more than maxPullRequestsPerWindow pull requests, whose list is empty, and nil for
// every other day (listPullRequestsInWindows).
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

// ReadDaysDeploys reads what ReadDeploys reads for each day of settings.DeployRepo, and with
// applies also the answered days' apply runs (DaysDeploys.Applies). It bounds each day's own
// started and apply runs separately. If either exceeds maxRunsPerWindow, the day alone is refused
// by name, started runs taking precedence: it gets no Deploys, no earlier read for it, and no
// job read for runs listed only for refused days.
//
// For the days that hold a deploy it reads, in one statement, the pull requests merged before
// each day whose stored deploy is one of the day's (Deploys.Earlier, listEarlierPullRequests). A
// day whose deploys shipped more than maxPullRequestsPerWindow of them is refused as well, with no
// Deploys and a refusal naming them (RefusedEarlierPullRequests). All other days are answered whole.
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
			`+earlierPullRequests("$1", "array(select r.run_id from unnest($3::bigint[], $4::bigint[]) as r(i, run_id) where r.i = d.i)", "d.before_at")+`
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

// ReadCIDays answers what ReadCIRows answers for each day of deployRepo. It lists PR-checks runs
// and deploy pushes separately, each bounded on its own for each day. A day past either bound is
// refused alone by name, with no runs or jobs; the PR-checks refusal wins if both exceed the
// bound. For every other day it reads all PR-checks jobs (daysSideBySide days at once) and the
// named deploy jobs (one statement for the answered days).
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
			checks, checksRefused, err = listRunsStartedOnDays(ctx, pool, deployRepo, DeliveryRunKindPRChecks, "", "pull_request", from, to)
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
