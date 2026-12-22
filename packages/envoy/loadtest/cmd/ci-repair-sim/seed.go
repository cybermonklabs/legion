package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// The seed's id ranges, below every id the run makes (world.go).
const (
	seedSuiteBase = 1_000_000_000
	seedRunBase   = 2_000_000_000
	seedCheckBase = 10_000_000_000
	// seedChecksPerSuite is the id block of one suite's check runs: attempt 1's from 0, attempt 2's
	// from seedChecksPerSuite/2.
	seedChecksPerSuite = 600
	// givenUpBase is the id range of the year's given-up need-10 suites and runs.
	givenUpBase = 3_000_000_000
	// givenUp is the plan's estimate of a year's given-up need-10 rows (plan line 792): lost
	// workflow_run completions at 0.1 % of a year of runs at the 168-hour median mix.
	givenUp = 69000
)

// SeedSummary is what the seed wrote, with the readings it wrote them from.
type SeedSummary struct {
	At             time.Time      `json:"at"`
	Days           []SeedDay      `json:"days"`
	Rows           map[string]int `json:"rows"`
	Askable        AskableCount   `json:"askable_heads"`
	GivenUp        int            `json:"given_up_need_10_rows"`
	Seconds        float64        `json:"seconds"`
	JobsPerSuite   float64        `json:"jobs_per_suite"`
	ScaleAttempts  float64        `json:"scale_attempts"`
	ScaleJobs      float64        `json:"scale_jobs"`
	MedianFilledIn []string       `json:"median_filled_in_days"`
}

// SeedDay is one seeded day: the ci_job_times day it copies (or the median of the full days for a
// day the table does not hold), and the suites, check runs and heads it wrote.
type SeedDay struct {
	Day       string `json:"day"`
	From      string `json:"from"`
	Suites    int    `json:"suites"`
	CheckRuns int    `json:"check_runs"`
	Heads     int    `json:"heads"`
}

// AskableCount is the estimate of production's askable heads the seed writes, and how it was made.
type AskableCount struct {
	OpenPRs     int    `json:"open_pull_requests"`
	FormerHeads int    `json:"former_heads"`
	MergedPRs   int    `json:"merged_in_30_days"`
	Total       int    `json:"askable_heads"`
	Estimate    string `json:"estimate"`
	ReadAt      string `json:"read_at"`
	Query       string `json:"query"`
	NotMeasured string `json:"not_production"`
}

// askableEstimate is the askable heads the seed writes, from ci_job_times's pull requests (Shapes):
// the pull requests whose last run was in the last two days of the read are taken as open, with
// their heads as current and former heads; every other pull request of the read is taken as merged,
// scaled from the days the table holds to 30.
func askableEstimate(s *Shapes) AskableCount {
	pr := s.PullRequests
	first, _ := time.Parse(time.DateOnly, pr.FirstLastDay)
	last, _ := time.Parse(time.DateOnly, s.Daily[len(s.Daily)-1].Day)
	days := last.Sub(first).Hours()/24 + 1
	merged := int(math.Round(float64(pr.PRs-pr.RecentPRs) * 30 / days))
	return AskableCount{OpenPRs: pr.RecentPRs, FormerHeads: pr.RecentPRHeads - pr.RecentPRs, MergedPRs: merged,
		Total: pr.RecentPRHeads + merged, ReadAt: s.ReadAt["pull_requests"], Query: s.Queries["pull_requests"],
		Estimate: fmt.Sprintf("open: the %d pull requests whose last run was on the read's last two days, with their %d heads; merged in 30 days: the other %d pull requests of the %.0f days ci_job_times holds, times 30/%.0f",
			pr.RecentPRs, pr.RecentPRHeads, pr.PRs-pr.RecentPRs, days, days),
		NotMeasured: "an estimate from BigQuery ci_job_times, not production's pull_request_heads, which no reader of this run can read"}
}

// seedCmd writes the seed into Dispatch's database (migrated, so after Dispatch's first start).
func seedCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	database := fs.String("database", "", "Dispatch's database URL")
	out := fs.String("out", "", "the seed's summary file")
	workers := fs.Int("workers", 8, "days seeded at once")
	pinnedAt := fs.String("at", "", "RFC3339Nano seed time; by default use the current clock")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *database == "" || *out == "" {
		return errors.New("seed needs -database and -out")
	}
	at := time.Now().UTC()
	if *pinnedAt != "" {
		var err error
		at, err = time.Parse(time.RFC3339Nano, *pinnedAt)
		if err != nil {
			return fmt.Errorf("seed -at: %w", err)
		}
		at = at.UTC()
	}
	shapes, err := loadShapes()
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, *database)
	if err != nil {
		return err
	}
	defer pool.Close()
	summary, err := seed(ctx, pool, shapes, at, *workers)
	if err != nil {
		return err
	}
	return writeJSON(*out, summary)
}

// seedJobs is the busiest hour's jobs per attempt-1 run, each kept at keep, the counts one seeded
// suite's runs are drawn from: the run's own distribution.
func seedJobs(s *Shapes, keep float64) []int {
	var counts []int
	for _, h := range s.Heads {
		for _, r := range h.Runs {
			counts = append(counts, max(1, int(math.Round(float64(len(r.Jobs))*keep))))
		}
	}
	slices.Sort(counts)
	return counts
}

// seed writes 30 days of the CI record before at: for each day, the suites (each one workflow run,
// 5 % with a second attempt) and their check runs and workflow jobs at that day's ci_job_times
// counts scaled as the run scales the busiest hour; every object completed, every suite whole, so
// no need is owed. Then the askable heads (askableEstimate) on the seeded pull-request heads, and
// the year's given-up need-10 rows. The rows go in by INSERT … SELECT from generate_series, a day a
// statement per table, workers days at once.
func seed(ctx context.Context, pool *pgxpool.Pool, s *Shapes, at time.Time, workers int) (SeedSummary, error) {
	started := time.Now()
	hourRuns, hourJobs := s.runsAndJobs()
	runsPerHour := rateWorkflowRuns / 3 / (1 + shareReRun)
	keep := rateCheckRuns / 2 / (runsPerHour * float64(hourJobs) / float64(hourRuns) * (1 + shareReRun))
	jobs := seedJobs(s, keep)
	mean := 0.0
	for _, j := range jobs {
		mean += float64(j)
	}
	mean /= float64(len(jobs))
	// The measured hour's attempts (re-runs included) and jobs, against the rates file's.
	scaleAttempts := rateWorkflowRuns / 3 / (float64(hourRuns) * (1 + shareReRun))
	scaleJobs := rateCheckRuns / 2 / (float64(hourJobs) * (1 + shareReRun))
	full := slices.Clone(s.Daily[1:])
	median := func(get func(DailyCount) int) int {
		vals := make([]int, len(full))
		for i, d := range full {
			vals[i] = get(d)
		}
		sort.Ints(vals)
		return vals[len(vals)/2]
	}
	byDay := map[string]DailyCount{}
	for _, d := range full {
		byDay[d.Day] = d
	}
	summary := SeedSummary{At: at, Rows: map[string]int{}, Askable: askableEstimate(s), GivenUp: givenUp, JobsPerSuite: mean,
		ScaleAttempts: scaleAttempts, ScaleJobs: scaleJobs}
	type dayPlan struct {
		index      int
		start      time.Time
		suites     int
		heads      int
		firstSuite int64
		firstHead  int64
	}
	var plans []dayPlan
	var suiteNext, headNext int64
	for i := 30; i >= 1; i-- {
		day := at.Truncate(24 * time.Hour).Add(-time.Duration(i) * 24 * time.Hour)
		key := day.Format(time.DateOnly)
		count, ok := byDay[key]
		from := key
		if !ok {
			count = DailyCount{Day: key, Attempts: median(func(d DailyCount) int { return d.Attempts }),
				Jobs: median(func(d DailyCount) int { return d.Jobs }), Heads: median(func(d DailyCount) int { return d.Heads })}
			from = "median of " + full[0].Day + " to " + full[len(full)-1].Day
			summary.MedianFilledIn = append(summary.MedianFilledIn, key)
		}
		suites := int(math.Round(float64(count.Attempts) * scaleAttempts / (1 + shareReRun)))
		heads := int(math.Round(float64(count.Heads) * scaleAttempts))
		plans = append(plans, dayPlan{index: 30 - i, start: day, suites: suites, heads: max(1, heads), firstSuite: suiteNext, firstHead: headNext})
		summary.Days = append(summary.Days, SeedDay{Day: key, From: from, Suites: suites, Heads: heads,
			CheckRuns: int(math.Round(float64(suites) * mean * (1 + shareReRun)))})
		suiteNext += int64(suites)
		headNext += int64(heads)
	}
	if _, err := pool.Exec(ctx, `create table if not exists ci_repair_sim_jobs (i integer primary key, jobs integer not null)`); err != nil {
		return summary, err
	}
	if _, err := pool.Exec(ctx, `insert into ci_repair_sim_jobs select i - 1, ($1::integer[])[i] from generate_subscripts($1::integer[], 1) i
		on conflict (i) do nothing`, jobs); err != nil {
		return summary, err
	}
	var mu sync.Mutex
	var firstErr error
	// The seed is the run's longest silent stretch, and the pod's output directory is gone when
	// the Job ends, so each day says when it is done: a seed a deadline kills still says how far
	// it came.
	done := 0
	work := make(chan dayPlan)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for p := range work {
				rows, err := seedDay(ctx, pool, p.start, p.suites, p.heads, p.firstSuite, p.firstHead, len(jobs))
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = fmt.Errorf("seed %s: %w", p.start.Format(time.DateOnly), err)
				}
				for k, v := range rows {
					summary.Rows[k] += v
				}
				done++
				fmt.Printf("seed: %d of %d days, %s in\n", done, len(plans), time.Since(started).Round(time.Second))
				mu.Unlock()
			}
		})
	}
	for _, p := range plans {
		work <- p
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return summary, firstErr
	}
	fmt.Printf("seed: the days are in, %s so far; the askable heads and the given-up rows follow\n", time.Since(started).Round(time.Second))
	rows, err := seedAskable(ctx, pool, summary.Askable, headNext, at)
	if err != nil {
		return summary, err
	}
	for k, v := range rows {
		summary.Rows[k] += v
	}
	rows, err = seedGivenUp(ctx, pool, at)
	if err != nil {
		return summary, err
	}
	for k, v := range rows {
		summary.Rows[k] += v
	}
	if _, err := pool.Exec(ctx, `drop table ci_repair_sim_jobs`); err != nil {
		return summary, err
	}
	for _, table := range []string{"ci_check_runs", "ci_check_suites", "ci_workflow_runs", "ci_workflow_jobs", "pull_request_heads", "pull_request_former_heads"} {
		if _, err := pool.Exec(ctx, "analyze "+table); err != nil {
			return summary, err
		}
	}
	summary.Seconds = time.Since(started).Seconds()
	return summary, nil
}

// seedSHA is the SQL expression of seeded head number h's 40-hex commit.
const seedSHA = `md5('ci-repair-sim seed head ' || %[1]s) || substr(md5('ci-repair-sim seed tail ' || %[1]s), 1, 8)`

// The kinds of a seeded head, by its number modulo the busiest hour's 712 heads: 394 of pull
// requests, 196 merge-group (6 of them default-branch push heads too), 13 push, and 109 other.
const seedHeadKind = `case when %[1]s %% 712 < 394 then 'pull_request' when %[1]s %% 712 < 590 then 'merge_group'
	when %[1]s %% 712 < 603 then 'push' else 'other' end`

// seedDay writes one day: suites suites over heads heads, numbered from firstSuite and firstHead.
func seedDay(ctx context.Context, pool *pgxpool.Pool, day time.Time, suites, heads int, firstSuite, firstHead int64, shapes int) (map[string]int, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	rows := map[string]int{}
	sha := fmt.Sprintf(seedSHA, "s.head::text")
	kind := fmt.Sprintf(seedHeadKind, "s.head")
	// The day's suites: each its head, its time across the day, its jobs, and whether it re-ran.
	if _, err := conn.Exec(ctx, `create temp table seed_suites (n bigint, suite bigint, head bigint, at timestamptz, jobs integer,
		rerun boolean, sha text, kind text, repo text, repository_id bigint)`); err != nil {
		return nil, err
	}
	defer conn.Exec(context.WithoutCancel(ctx), `drop table if exists seed_suites`)
	if _, err := conn.Exec(ctx, fmt.Sprintf(`insert into seed_suites
		select s.n, s.suite, s.head, s.at, s.jobs, s.rerun, %[1]s, %[2]s,
			'simorg/repo-' || lpad((s.head %% 8)::text, 2, '0'), 1000 + s.head %% 8
		from (
			select n, $1::bigint + $3::bigint + n as suite, $4::bigint + (n * $5::bigint) / $2::bigint as head,
				$6::timestamptz + (n * interval '86400 seconds') / $2::integer as at,
				j.jobs, (hashint8(n + $1::bigint)::bigint %% 100 + 100) %% 100 < 5 as rerun
			from generate_series(0, $2::bigint - 1) n
			join ci_repair_sim_jobs j on j.i = ((hashint8(n * 7919 + $3::bigint)::bigint %% $7::bigint + $7::bigint) %% $7::bigint)::integer
		) s`, sha, kind), int64(seedSuiteBase), suites, firstSuite, firstHead, int64(heads), day, int64(shapes)); err != nil {
		return nil, err
	}
	statements := []struct{ table, sql string }{
		{"ci_check_suites", `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			head_branch, latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, first_stored_at, first_delivery_at,
			last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select suite, repository_id, repo, sha, 15368, 'github-actions', 'completed', 'success',
				case kind when 'pull_request' then 'pr-' || head when 'merge_group' then 'gh-readonly-queue/main/pr-' || head else 'main' end,
				jobs, kind = 'pull_request', at + case when rerun then interval '50 minutes' else interval '20 minutes' end,
				case when rerun then 2 else 1 end, at, at, at + case when rerun then interval '50 minutes' else interval '20 minutes' end,
				at + case when rerun then interval '50 minutes' else interval '20 minutes' end, suite, 1, 'seed'
			from seed_suites`},
		{"ci_workflow_runs", `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch,
			on_default_branch, status, conclusion, run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at,
			last_message_at, stream_seq, stream_epoch, delivery)
			select $1::bigint + (suite - $2::bigint), a, suite, repo, sha, '.github/workflows/workflow-' || (suite % 7) || '.yaml',
				case kind when 'merge_group' then 'merge_group' when 'push' then 'push' when 'pull_request' then 'pull_request' else 'workflow_dispatch' end,
				case kind when 'pull_request' then 'pr-' || head when 'merge_group' then 'gh-readonly-queue/main/pr-' || head else 'main' end,
				kind = 'push', 'completed', 'success', at + (a - 1) * interval '30 minutes', at + (a - 1) * interval '30 minutes' + interval '20 minutes',
				at + (a - 1) * interval '30 minutes', at + (a - 1) * interval '30 minutes',
				at + (a - 1) * interval '30 minutes' + interval '20 minutes', at + (a - 1) * interval '30 minutes' + interval '20 minutes',
				suite * 4 + a, 1, 'seed'
			from seed_suites cross join lateral generate_series(1, case when rerun then 2 else 1 end) a`},
		{"ci_check_runs", `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id,
			status, conclusion, started_at, completed_at, html_url, output_title, output_summary, first_stored_at, first_delivery_at,
			last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select $3::bigint + (suite - $2::bigint) * $4::bigint + (a - 1) * ($4::bigint / 2) + j, repository_id, repo, sha, 'job-' || j,
				15368, 'github-actions', suite, 'completed', case when j % 10 < 7 then 'skipped' else 'success' end,
				at + (a - 1) * interval '30 minutes' + interval '1 minute', at + (a - 1) * interval '30 minutes' + interval '15 minutes',
				'https://github.com/' || repo || '/actions/runs/' || ($1::bigint + (suite - $2::bigint)) || '/job/' || ($3::bigint + (suite - $2::bigint) * $4::bigint + (a - 1) * ($4::bigint / 2) + j),
				case when j % 10 < 7 then '' else 'Tests passed' end, case when j % 10 < 7 then '' else repeat('All checks passed. ', 10) end,
				at + (a - 1) * interval '30 minutes', at + (a - 1) * interval '30 minutes',
				at + (a - 1) * interval '30 minutes' + interval '15 minutes', at + (a - 1) * interval '30 minutes' + interval '15 minutes',
				suite * 400 + a * 200 + j, 1, 'seed'
			from seed_suites cross join lateral generate_series(1, case when rerun then 2 else 1 end) a
			cross join lateral generate_series(0, least(jobs, $4::integer / 2) - 1) j`},
		{"ci_workflow_jobs", `insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion, started_at,
			completed_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select $3::bigint + (suite - $2::bigint) * $4::bigint + (a - 1) * ($4::bigint / 2) + j, repo, sha, $1::bigint + (suite - $2::bigint), a,
				'completed', case when j % 10 < 7 then 'skipped' else 'success' end,
				at + (a - 1) * interval '30 minutes' + interval '1 minute', at + (a - 1) * interval '30 minutes' + interval '15 minutes',
				at + (a - 1) * interval '30 minutes', at + (a - 1) * interval '30 minutes',
				at + (a - 1) * interval '30 minutes' + interval '15 minutes', at + (a - 1) * interval '30 minutes' + interval '15 minutes',
				suite * 400 + a * 200 + j, 1, 'seed'
			from seed_suites cross join lateral generate_series(1, case when rerun then 2 else 1 end) a
			cross join lateral generate_series(0, least(jobs, $4::integer / 2) - 1) j`},
	}
	for _, st := range statements {
		args := []any{}
		switch st.table {
		case "ci_workflow_runs":
			args = []any{int64(seedRunBase), int64(seedSuiteBase)}
		case "ci_check_runs", "ci_workflow_jobs":
			args = []any{int64(seedRunBase), int64(seedSuiteBase), int64(seedCheckBase), int64(seedChecksPerSuite)}
		}
		tag, err := conn.Exec(ctx, st.sql, args...)
		if err != nil {
			return rows, fmt.Errorf("%s: %w", st.table, err)
		}
		rows[st.table] += int(tag.RowsAffected())
	}
	return rows, nil
}

// seedAskable writes the askable heads onto the seeded pull-request heads, newest first, in each of
// the 8 repositories its eighth of each count: the open pull requests, each with its share of the
// former heads and its current head the newest, then the merged ones, each its final head, merged
// an hour after it, spread over 29 days. A former head and its pull request's row are of one
// repository. Each row is read (checked_at, the build's attribution rule, ci_read_sha at its head),
// so neither reconcile reads it from GitHub.
func seedAskable(ctx context.Context, pool *pgxpool.Pool, a AskableCount, heads int64, at time.Time) (map[string]int, error) {
	rows := map[string]int{}
	kind := fmt.Sprintf(seedHeadKind, "h")
	sha := fmt.Sprintf(seedSHA, "h::text")
	const repos = 8
	// pr_heads numbers the seeded pull-request heads of each repository newest first.
	prHeads := fmt.Sprintf(`select row_number() over (partition by repo order by h desc) - 1 as k, h, sha, repo
		from (select h, %s as sha, 'simorg/repo-' || lpad((h %% %d)::text, 2, '0') as repo
			from generate_series(0, $1::bigint - 1) h where %s = 'pull_request') x`, sha, repos, kind)
	openFormer := (a.OpenPRs + a.FormerHeads) / repos
	merged := max(a.MergedPRs/repos, 1)
	perPR := float64(a.OpenPRs+a.FormerHeads) / float64(a.OpenPRs)
	tag, err := pool.Exec(ctx, fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at,
			checked_at, attribution_rule, ci_read_sha)
		select repo, 200000 + floor(k / $2::float8)::integer, sha, 'seed-pr', 'main', 'open', $4::timestamptz - (k * interval '30 seconds'), now(), $5, sha
		from (%s) p
		where k < $3 and k = ceil(floor(k / $2::float8) * $2::float8)
		on conflict do nothing`, prHeads), heads, perPR, openFormer, at, delivery.AttributionRuleVersion)
	if err != nil {
		return rows, fmt.Errorf("open pull requests: %w", err)
	}
	rows["pull_request_heads"] += int(tag.RowsAffected())
	tag, err = pool.Exec(ctx, fmt.Sprintf(`insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at)
		select p.repo, h.number, p.sha, $4::timestamptz - (p.k * interval '30 seconds'), $4::timestamptz - (p.k * interval '30 seconds') + interval '10 minutes'
		from (%s) p
		join pull_request_heads h on h.repo = p.repo and h.number = 200000 + floor(p.k / $2::float8)::integer and h.head_sha <> p.sha
		where p.k < $3
		on conflict do nothing`, prHeads), heads, perPR, openFormer, at)
	if err != nil {
		return rows, fmt.Errorf("former heads: %w", err)
	}
	rows["pull_request_former_heads"] += int(tag.RowsAffected())
	tag, err = pool.Exec(ctx, fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at,
			checked_at, attribution_rule, ci_read_sha, merged_at)
		select repo, 300000 + k::integer, sha, 'seed-merged', 'main', 'merged', $3::timestamptz - ((k - $2) * $4::float8 * interval '1 second'), now(), $5, sha,
			$3::timestamptz - ((k - $2) * $4::float8 * interval '1 second') + interval '1 hour'
		from (%s) p
		where k >= $2 and k < $2 + $6
		on conflict do nothing`, prHeads), heads, openFormer, at, 29*86400/float64(merged), delivery.AttributionRuleVersion, merged)
	if err != nil {
		return rows, fmt.Errorf("merged pull requests: %w", err)
	}
	rows["pull_request_heads"] += int(tag.RowsAffected())
	return rows, nil
}

// seedGivenUp writes the year's given-up need-10 rows: a suite completed by attempt 1 whose attempt 1
// is held in progress, read an hour after its origin and still running, its origin spread over the
// year before at less the last two days, so each gave up 24 hours after it.
func seedGivenUp(ctx context.Context, pool *pgxpool.Pool, at time.Time) (map[string]int, error) {
	rows := map[string]int{}
	tag, err := pool.Exec(ctx, `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			head_branch, latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, first_stored_at, first_delivery_at,
			last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		select $1::bigint + n, 1000 + n % 8, 'simorg/repo-' || lpad((n % 8)::text, 2, '0'), md5('given up ' || n) || substr(md5('tail ' || n), 1, 8),
			15368, 'github-actions', 'completed', 'success', 'main', 3, false, t, 1, t - interval '20 minutes', t - interval '20 minutes', t, t,
			$1::bigint + n, 1, 'seed'
		from generate_series(0, $2::bigint - 1) n,
			lateral (select $3::timestamptz - interval '2 days' - (n * interval '363 days') / $2::integer as t) times`,
		int64(givenUpBase), givenUp, at)
	if err != nil {
		return rows, fmt.Errorf("given-up suites: %w", err)
	}
	rows["ci_check_suites"] += int(tag.RowsAffected())
	tag, err = pool.Exec(ctx, `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch,
			on_default_branch, status, conclusion, run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at,
			last_message_at, read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
		select $1::bigint + n, 1, $1::bigint + n, 'simorg/repo-' || lpad((n % 8)::text, 2, '0'), md5('given up ' || n) || substr(md5('tail ' || n), 1, 8),
			'.github/workflows/workflow-0.yaml', 'workflow_dispatch', 'branch-' || n, false, 'in_progress', '', t - interval '20 minutes',
			t - interval '19 minutes', t - interval '20 minutes', t - interval '20 minutes', t - interval '19 minutes', t + interval '1 hour',
			t + interval '1 hour', 200, 'object', $1::bigint + n, 1, 'seed'
		from generate_series(0, $2::bigint - 1) n,
			lateral (select $3::timestamptz - interval '2 days' - (n * interval '363 days') / $2::integer as t) times`,
		int64(givenUpBase), givenUp, at)
	if err != nil {
		return rows, fmt.Errorf("given-up runs: %w", err)
	}
	rows["ci_workflow_runs"] += int(tag.RowsAffected())
	return rows, nil
}
