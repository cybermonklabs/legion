package delivery

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func readAll(ctx context.Context, q store.Queryer, reads ...func(context.Context) error) error {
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
	PullRequests []deliverydata.DeliveryPullRequest
	ApplyRuns    []deliverydata.DeliveryRun
	ApplyJobs    map[int64][]deliverydata.DeliveryRunJob
}

func ReadMergedRows(ctx context.Context, q store.Queryer, settings DeliverySettings, from, to time.Time) (MergedRows, error) {
	var rows MergedRows
	err := readAll(ctx, q, func(ctx context.Context) (err error) {
		rows.PullRequests, err = deliverystore.ListPullRequestsInWindow(ctx, q, from, to)
		return err
	}, func(ctx context.Context) error {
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
	Runs    []deliverydata.DeliveryRun
	Jobs    map[int64][]deliverydata.DeliveryRunJob
}

func (r ApplyRows) ReachedBound() bool { return len(r.Runs) >= deliverystore.MaxRunsPerWindow }
func ReadApplyRows(ctx context.Context, q store.Queryer, settings DeliverySettings, from time.Time) (ApplyRows, error) {
	runs, err := deliverystore.ListRuns(ctx, q, settings.DeployRepo, deliverydata.DeliveryRunKindDeploy, "main", from)
	if err != nil {
		return ApplyRows{}, err
	}
	jobs, err := deliverystore.ListRunJobsForRuns(ctx, q, settings.DeployRepo, runIDsOf(runs), settings.Production().JudgedJobNames())
	if err != nil {
		return ApplyRows{}, err
	}
	return ApplyRows{from: from, Runs: runs, Jobs: jobs}, nil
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
	rows := ApplyRows{from: from, windows: windows, Runs: []deliverydata.DeliveryRun{}, Jobs: map[int64][]deliverydata.DeliveryRunJob{}}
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

func ReadWindowRows(ctx context.Context, pool *store.Pool, settings DeliverySettings, from, to time.Time, failedJobs, deploys bool) (MergedRows, Deploys, error) {
	var rows MergedRows
	var window Deploys
	err := poolguard.ReadSideBySide(ctx, func(ctx context.Context) (err error) {
		rows.PullRequests, err = deliverystore.ListPullRequestsInWindow(ctx, pool, from, to)
		return err
	}, func(ctx context.Context) error {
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
func readWindowRuns(ctx context.Context, pool *store.Pool, settings DeliverySettings, from, to time.Time, failedJobs, deploys bool) (applies, started deliverydata.RunsWithJobs, err error) {
	production := settings.Production()
	listed, err := deliverystore.ListWindowRuns(ctx, pool, settings.DeployRepo, production, from, to, deploys)
	if err != nil {
		return deliverydata.RunsWithJobs{}, deliverydata.RunsWithJobs{}, err
	}
	names := production.JudgedJobNames()
	var named, failed map[int64][]deliverydata.DeliveryRunJob
	reads := []func(context.Context) error{func(ctx context.Context) (err error) {
		named, err = deliverystore.ListRunJobsForRuns(ctx, pool, settings.DeployRepo, listed.IDs, names)
		return err
	}}
	if failedJobs {
		applyIDs := runIDsOf(listed.Apply)
		reads = append(reads, func(ctx context.Context) (err error) {
			failed, err = deliverystore.ListRunJobsFailedForRuns(ctx, pool, settings.DeployRepo, applyIDs, names)
			return err
		})
	}
	if err := poolguard.ReadSideBySide(ctx, reads...); err != nil {
		return deliverydata.RunsWithJobs{}, deliverydata.RunsWithJobs{}, err
	}
	return deliverydata.RunsWithJobs{Runs: listed.Apply, Jobs: namedAndFailedJobs(listed.Apply, named, failed)}, deliverydata.RunsWithJobs{Runs: listed.Started, Jobs: namedAndFailedJobs(listed.Started, named, nil)}, nil
}

type HistoryRows struct {
	PullRequests []deliverydata.DeliveryPullRequest
	Deploys      map[string]deliverydata.RunsWithJobs
}

func ReadHistoryRows(ctx context.Context, pool *store.Pool, repos, names []string, to time.Time) (HistoryRows, error) {
	rows := HistoryRows{Deploys: make(map[string]deliverydata.RunsWithJobs, len(repos))}
	deploys := make([]deliverydata.RunsWithJobs, len(repos))
	reads := []func(context.Context) error{func(ctx context.Context) (err error) {
		rows.PullRequests, err = deliverystore.ListPullRequestsMergedBefore(ctx, pool, to)
		return err
	}}
	for i, repo := range repos {
		reads = append(reads, func(ctx context.Context) (err error) {
			deploys[i].Runs, err = deliverystore.ListDeployRunsOnMain(ctx, pool, repo)
			return err
		}, func(ctx context.Context) (err error) {
			deploys[i].Jobs, err = deliverystore.ListDeployRunJobsOnMain(ctx, pool, repo, names)
			return err
		})
	}
	if err := poolguard.ReadSideBySide(ctx, reads...); err != nil {
		return HistoryRows{}, err
	}
	for i, repo := range repos {
		rows.Deploys[repo] = deploys[i]
	}
	return rows, nil
}

type Deploys struct {
	Started deliverydata.RunsWithJobs
	Applies []deliverydata.Apply
	Earlier []deliverydata.DeliveryPullRequest
}

func ReadDeploys(ctx context.Context, q store.Queryer, settings DeliverySettings, from, to time.Time) (Deploys, error) {
	started, err := listRunsWithJobsStartedIn(ctx, q, settings.DeployRepo, deliverydata.DeliveryRunKindDeploy, "main", "", from, to, settings.Production().JudgedJobNames())
	if err != nil {
		return Deploys{}, err
	}
	return deploysOf(ctx, q, settings, from, started)
}
func deploysOf(ctx context.Context, q store.Queryer, settings DeliverySettings, from time.Time, started deliverydata.RunsWithJobs) (Deploys, error) {
	deploys := Deploys{Started: started, Applies: deliverydata.ProductionApplies(started.Runs, started.Jobs, settings.Production()).Applies}
	if len(deploys.Applies) == 0 {
		return deploys, nil
	}
	ids := make([]int64, len(deploys.Applies))
	for i, apply := range deploys.Applies {
		ids[i] = apply.RunID
	}
	var err error
	deploys.Earlier, err = deliverystore.EarlierPullRequests(ctx, q, settings.DeployRepo, ids, from)
	if err != nil {
		return Deploys{}, err
	}
	return deploys, nil
}
func (d Deploys) ShippedBy(window []deliverydata.DeliveryPullRequest) map[int64][]*deliverydata.DeliveryPullRequest {
	deploys := make(map[int64]bool, len(d.Applies))
	for _, apply := range d.Applies {
		deploys[apply.RunID] = true
	}
	shipped := map[int64][]*deliverydata.DeliveryPullRequest{}
	for _, prs := range [][]deliverydata.DeliveryPullRequest{window, d.Earlier} {
		for i := range prs {
			if deploy := prs[i].Deploy; deploy != nil && deploy.RunID != nil && deploys[*deploy.RunID] {
				shipped[*deploy.RunID] = append(shipped[*deploy.RunID], &prs[i])
			}
		}
	}
	return shipped
}

type CIRows struct{ Checks, Deploys deliverydata.RunsWithJobs }

func ReadCIRows(ctx context.Context, q store.Queryer, repo string, from, to time.Time, names []string) (CIRows, error) {
	var rows CIRows
	err := readAll(ctx, q, func(ctx context.Context) (err error) {
		rows.Checks, err = listRunsWithEveryJobStartedIn(ctx, q, repo, deliverydata.DeliveryRunKindPRChecks, "", "pull_request", from, to)
		return err
	}, func(ctx context.Context) (err error) {
		rows.Deploys, err = listRunsWithJobsStartedIn(ctx, q, repo, deliverydata.DeliveryRunKindDeploy, "main", "push", from, to, names)
		return err
	})
	if err != nil {
		return CIRows{}, err
	}
	return rows, nil
}

const daysSideBySide = 4

func dayWindows(days []time.Time) (from, to []time.Time, err error) {
	from, to = make([]time.Time, len(days)), make([]time.Time, len(days))
	for i, day := range days {
		if i > 0 && day.Before(to[i-1]) {
			return nil, nil, fmt.Errorf("day %s follows day %s: each day's window [day, day+1) must start at or after the end of the previous day's window", day.Format(time.RFC3339), days[i-1].Format(time.RFC3339))
		}
		from[i], to[i] = day, day.AddDate(0, 0, 1)
	}
	return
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
func readEachDay(ctx context.Context, days int, read func(context.Context, int) error) error {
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
func ListPullRequestsOnDays(ctx context.Context, q store.Queryer, days []time.Time) ([][]deliverydata.DeliveryPullRequest, []*deliverydata.RefusedWindow, error) {
	from, to, err := dayWindows(days)
	if err != nil {
		return nil, nil, err
	}
	return deliverystore.ListPullRequestsInWindows(ctx, q, from, to)
}

type DaysDeploys struct {
	Deploys []Deploys
	Refused []*deliverydata.RefusedWindow
	Applies ApplyRows
}

func ReadDaysDeploys(ctx context.Context, pool *store.Pool, settings DeliverySettings, days []time.Time, applies bool) (DaysDeploys, error) {
	from, to, err := dayWindows(days)
	if err != nil {
		return DaysDeploys{}, err
	}
	read := DaysDeploys{Deploys: make([]Deploys, len(days))}
	if len(days) == 0 {
		read.Refused = []*deliverydata.RefusedWindow{}
		return read, nil
	}
	repo, production := settings.DeployRepo, settings.Production()
	names := production.JudgedJobNames()
	var runs []deliverydata.DeliveryRun
	if applies {
		listed, err := deliverystore.ReadDaysRuns(ctx, pool, repo, from, to, production)
		if err != nil {
			return DaysDeploys{}, fmt.Errorf("read the deploy runs of %d days: %w", len(days), err)
		}
		runs, read.Refused = deliverystore.RefuseDayRuns(listed, repo, from, to)
	} else {
		started, refused, err := deliverystore.ListRunsStartedOnDays(ctx, pool, repo, deliverydata.DeliveryRunKindDeploy, "main", "", from, to)
		if err != nil {
			return DaysDeploys{}, fmt.Errorf("read the deploy runs of %d days: %w", len(days), err)
		}
		read.Refused = refused
		runs = slices.Concat(started...)
	}
	ids := runIDsOf(runs)
	jobs, err := deliverystore.ListRunJobsForRuns(ctx, pool, repo, ids, names)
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
	started := make([]deliverydata.RunsWithJobs, len(days))
	for i := range started {
		if read.Refused[i] == nil {
			started[i] = deliverydata.RunsWithJobs{Runs: []deliverydata.DeliveryRun{}, Jobs: map[int64][]deliverydata.DeliveryRunJob{}}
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
	var shipped [][]deliverydata.Apply
	for i := range days {
		if read.Refused[i] != nil {
			continue
		}
		slices.SortFunc(started[i].Runs, func(a, b deliverydata.DeliveryRun) int {
			return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.RunID, b.RunID))
		})
		read.Deploys[i] = Deploys{Started: started[i], Applies: deliverydata.ProductionApplies(started[i].Runs, started[i].Jobs, production).Applies}
		if len(read.Deploys[i].Applies) > 0 {
			shipping, before, shipped = append(shipping, i), append(before, from[i]), append(shipped, read.Deploys[i].Applies)
		}
	}
	if len(shipping) == 0 {
		return read, nil
	}
	prs, refused, err := deliverystore.ListEarlierPullRequests(ctx, pool, repo, before, shipped)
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

type CIDay struct {
	CIRows
	Refused *deliverydata.RefusedWindow
}

func ReadCIDays(ctx context.Context, pool *store.Pool, repo string, days []time.Time, names []string) ([]CIDay, error) {
	from, to, err := dayWindows(days)
	if err != nil {
		return nil, err
	}
	read := make([]CIDay, len(days))
	if len(days) == 0 {
		return read, nil
	}
	var checks, pushes [][]deliverydata.DeliveryRun
	var checksRefused, pushesRefused []*deliverydata.RefusedWindow
	err = poolguard.ReadSideBySide(ctx, func(ctx context.Context) (err error) {
		checks, checksRefused, err = deliverystore.ListRunsStartedOnDays(ctx, pool, repo, deliverydata.DeliveryRunKindPRChecks, "", "pull_request", from, to)
		return err
	}, func(ctx context.Context) (err error) {
		pushes, pushesRefused, err = deliverystore.ListRunsStartedOnDays(ctx, pool, repo, deliverydata.DeliveryRunKindDeploy, "main", "push", from, to)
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
	err = poolguard.ReadSideBySide(ctx, func(ctx context.Context) error {
		return readEachDay(ctx, len(days), func(ctx context.Context, day int) error {
			if read[day].Refused != nil {
				return nil
			}
			jobs, err := deliverystore.ListEveryRunJobForRuns(ctx, pool, repo, runIDsOf(checks[day]))
			if err != nil {
				return err
			}
			read[day].Checks = deliverydata.RunsWithJobs{Runs: checks[day], Jobs: jobs}
			return nil
		})
	}, func(ctx context.Context) error {
		var ids []int64
		for day, runs := range pushes {
			if read[day].Refused != nil {
				continue
			}
			for _, run := range runs {
				ids = append(ids, run.RunID)
			}
		}
		jobs, err := deliverystore.ListRunJobsForRuns(ctx, pool, repo, ids, names)
		if err != nil {
			return err
		}
		for day, runs := range pushes {
			if read[day].Refused != nil {
				continue
			}
			own := make(map[int64][]deliverydata.DeliveryRunJob, len(runs))
			for _, run := range runs {
				if held, named := jobs[run.RunID]; named {
					own[run.RunID] = held
				}
			}
			read[day].Deploys = deliverydata.RunsWithJobs{Runs: runs, Jobs: own}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return read, nil
}
