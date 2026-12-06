//go:build evalstiming

package evals

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// dayWriteTimingEnv names the variable that, set to statements, has TestAPagesDeliveryDaysAreTimed
// log too where the database time of the passes of every day went (statementTimes); the test takes
// no other value of it. dayWriteDaysEnv names how many days of that load it writes, fourteen where
// it is not set: the most the pod's drives may load (never bigger than 14 days), and a load of more
// goes to a Job in the builds namespace.
const (
	dayWriteTimingEnv = "EVALS_DAY_WRITE_TIMING"
	dayWriteDaysEnv   = "EVALS_DAY_WRITE_DAYS"
)

// top is the statements of the most time, at most n, each with its count and total, as lines.
func (s *statementTimes) top(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	shapes := slices.SortedFunc(maps.Keys(s.total), func(a, b string) int { return cmp.Compare(s.total[b], s.total[a]) })
	var lines []string
	for _, shape := range shapes[:min(n, len(shapes))] {
		lines = append(lines, fmt.Sprintf("%v in %d: %s", s.total[shape].Round(time.Millisecond), s.count[shape], shape))
	}
	return lines
}

// The run ids of the timed load: a day's deploy runs are timedDeployRuns + day*1000 + n, its
// PR-checks runs timedCheckRuns + day*1000 + n, below deliverytest's.
const (
	timedDeployRuns int64 = 7_000_000_000
	timedCheckRuns  int64 = 7_500_000_000
)

// TestAPagesDeliveryDaysAreTimed logs how long a refresher pass takes for each delivery day it
// writes, at ten times a deployment's run rate (200 deploy runs a day of the
// deploy workflow's four jobs and 600 PR-checks runs a day of 40 jobs, 24,000 jobs) over the days
// dayWriteDaysEnv names, beside deliverytest's five days: once every day is walked, five rounds
// each of one pass after the production job of one deploy run of one day moves, and one after one
// of each day's moves. Each round's per-day time is the pass's time over the delivery days it
// wrote, and the marginal one the difference of the two passes' times over the difference of their
// days: what one more day adds to a page, whatever the pass's own cost.
//
// The build tag evalstiming runs it, and the default run of the package does not compile it. Run
// it from packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a test database as the package's
// other tests need:
//
//	go test -tags evalstiming -count=1 -v -run '^TestAPagesDeliveryDaysAreTimed$' ./internal/dispatch/evals/
//
// EVALS_DAY_WRITE_TIMING=statements (dayWriteTimingEnv) adds the statement times.
func TestAPagesDeliveryDaysAreTimed(t *testing.T) {
	// Not parallel: it times a page's writes, which other tests' load would move.
	mode := os.Getenv(dayWriteTimingEnv)
	if mode != "" && mode != "statements" {
		t.Fatalf("%s=%q, and the only value %s takes is statements", dayWriteTimingEnv, mode, dayWriteTimingEnv)
	}
	days := 14
	if given := os.Getenv(dayWriteDaysEnv); given != "" {
		parsed, err := strconv.Atoi(given)
		if err != nil || parsed < 2 || parsed > 100 {
			t.Fatalf("%s=%q is no number of days from 2 to 100", dayWriteDaysEnv, given)
		}
		days = parsed
	}
	r := newRefresherRig(t)
	deliveries := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 5})
	settings, repo := deliveries.Settings, deliveries.DeployRepo
	var numbers []int32
	for _, pr := range deliveries.PullRequests {
		if pr.Repo == repo {
			numbers = append(numbers, int32(pr.Number))
		}
	}
	first := refresherToday.AddDate(0, 0, -days)
	production := settings.ProductionJobNames[0]
	began := time.Now()
	r.exec(t, "write the deploy runs of ten times a deployment's run rate", `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at,
			conclusion, url, head_branch, event, jobs_complete)
		select $1, id, 'deploy', null, md5(id::text), moment.at - interval '2 minutes', moment.at, moment.at, moment.at + interval '30 minutes',
			'success', 'https://example.invalid/runs/' || id, 'main', 'push', true
		from generate_series(0, $3::int - 1) as d cross join generate_series(0, 199) as n
		cross join lateral (select $4::bigint + d * 1000 + n as id, $2::timestamptz + make_interval(days => d, secs => n * 432) as at) as moment
	`, repo, first, days, timedDeployRuns)
	r.exec(t, "write their jobs", `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		select r.repo, r.run_id, job.name, r.started_at + job.offset_at, r.started_at + job.offset_at + interval '5 minutes', 'success'
		from delivery_runs r
		cross join (values ('build / image', interval '0 minutes'), ($4, interval '6 minutes'), ($5, interval '12 minutes'),
			($6, interval '24 minutes')) as job(name, offset_at)
		where r.repo = $1 and r.run_id >= $2 and r.run_id < $3
	`, repo, timedDeployRuns, timedCheckRuns, *settings.StagingApplyJobName, *settings.StagingE2EJobName, production)
	r.exec(t, "write the PR-checks runs of ten times a deployment's run rate", `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at,
			conclusion, url, head_branch, event, jobs_complete)
		select $1, id, 'pr_checks', ($5::int[])[1 + (d * 600 + n) % cardinality($5::int[])], md5(id::text), moment.at - interval '1 minute',
			moment.at, moment.at, moment.at + interval '20 minutes', 'success', 'https://example.invalid/runs/' || id, 'feature',
			'pull_request', true
		from generate_series(0, $3::int - 1) as d cross join generate_series(0, 599) as n
		cross join lateral (select $4::bigint + d * 1000 + n as id, $2::timestamptz + make_interval(days => d, secs => n * 144) as at) as moment
	`, repo, first, days, timedCheckRuns, numbers)
	r.exec(t, "write their jobs", `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		select r.repo, r.run_id, 'check-' || lpad(k::text, 2, '0'), r.started_at + make_interval(secs => k * 10),
			r.started_at + make_interval(secs => k * 10 + 300), case when k = 7 and r.run_id % 10 = 0 then 'failure' else 'success' end
		from delivery_runs r cross join generate_series(1, 40) as k
		where r.repo = $1 and r.run_id >= $2 and r.run_id < $3
	`, repo, timedCheckRuns, timedCheckRuns+1_000_000_000)
	r.exec(t, "analyze the load", `analyze`)
	loaded := time.Since(began)
	passes, _ := r.settle(t)
	t.Logf("%d days at ten times a deployment's run rate (%d deploy runs, %d PR-checks runs and %d jobs) loaded in %v and walked in %d passes, %v",
		days, r.count(t, `select count(*) from delivery_runs where kind = 'deploy'`), r.count(t, `select count(*) from delivery_runs where kind = 'pr_checks'`),
		r.count(t, `select count(*) from delivery_run_jobs`), loaded.Round(time.Millisecond), passes, (time.Since(began) - loaded).Round(time.Millisecond))
	var times *statementTimes
	if mode == "statements" {
		times = &statementTimes{total: map[string]time.Duration{}, count: map[string]int{}}
		r.registry = New(storetest.TracedStore(t, r.database, times), r.documents, r.registry.events, r.registry.attributor)
	}
	// pass moves the production job of the deploy run n of each of the first count days of the load
	// by shift seconds, makes one pass, and answers its time and the delivery days it wrote; with
	// times, the statements of a pass of every day are summed.
	pass := func(count, n, shift int) (time.Duration, int) {
		t.Helper()
		runs := make([]int64, count)
		for d := range count {
			runs[d] = timedDeployRuns + int64(d*days/count)*1000 + int64(n)
		}
		r.exec(t, "move the production job of a deploy run of each day", `
			update delivery_run_jobs set completed_at = completed_at + make_interval(secs => $4)
			where repo = $1 and run_id = any($2) and name = $3
		`, repo, runs, production, shift)
		if times != nil {
			times.mu.Lock()
			times.on = count == days
			times.mu.Unlock()
		}
		started := time.Now()
		report, _ := r.pass(t)
		return time.Since(started), len(deliveryDaysOf(report))
	}
	var perDay, marginal, ones, manys []time.Duration
	for round := range 5 {
		shift := 60
		if round%2 == 1 {
			shift = -60
		}
		one, oneDays := pass(1, 3+round, shift)
		many, manyDays := pass(days, 3+round, shift)
		ones, manys = append(ones, one), append(manys, many)
		perDay = append(perDay, many/time.Duration(max(manyDays, 1)))
		if manyDays > oneDays {
			marginal = append(marginal, (many-one)/time.Duration(manyDays-oneDays))
		}
		t.Logf("round %d: a pass of %d delivery days took %v, one of %d days %v", round, manyDays, many.Round(time.Millisecond), oneDays,
			one.Round(time.Millisecond))
	}
	t.Logf("at ten times a deployment's run rate over %d days: a pass of every day's change took a median %v, %v a delivery day; one of one day's "+
		"%v; one more day adds a median %v (marginal %v, per day %v)", days, median(manys).Round(time.Millisecond),
		median(perDay).Round(100*time.Microsecond), median(ones).Round(time.Millisecond), median(marginal).Round(100*time.Microsecond),
		marginal, perDay)
	if len(marginal) == 0 {
		t.Errorf("no round's pass of every day's change wrote more delivery days than its pass of one day's, so the times measure no day's cost")
	}
	if times != nil {
		times.mu.Lock()
		times.on = false
		times.mu.Unlock()
		t.Logf("the database time of the five passes of every day's change, by statement:\n\t%s", strings.Join(times.top(15), "\n\t"))
	}
}
