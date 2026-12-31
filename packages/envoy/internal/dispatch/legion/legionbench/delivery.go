package legionbench

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/linearhistory"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	productionJob   = "production-release / apply"
	stagingApplyJob = "staging-release / apply"
	stagingE2EJob   = "staging-e2e / run"
	rollupJob       = "checks-complete"
	firstRunID      = int64(9_000_000_001)
)

var authors = []string{"dev-ana", "dev-ben", "dev-chi", "dev-dai", "dev-eli"}

var deployStages = []struct {
	name   string
	median time.Duration
}{
	{"build / image", 6 * time.Minute}, {"build / assets", 4 * time.Minute}, {"migrate / check", 2 * time.Minute},
	{stagingApplyJob, 4 * time.Minute}, {stagingE2EJob, 16 * time.Minute}, {"production-release / plan", 2 * time.Minute},
	{productionJob, 6 * time.Minute}, {"notify / release", time.Minute},
}

const (
	buildStage        = 0
	stagingApplyStage = 3
	stagingE2EStage   = 4
	productionStage   = 6
)

type checkStage struct {
	name   string
	median time.Duration
	fails  float64
	runs   float64
}

var checkStages = func() []checkStage {
	stages := []checkStage{
		{"build / compile", 3 * time.Minute, 0.02, 1}, {"build / unit", 8 * time.Minute, 0.05, 1},
		{"lint", 90 * time.Second, 0.03, 1}, {"typecheck", 150 * time.Second, 0.02, 1},
		{"test / api", 12 * time.Minute, 0.04, 1}, {"test / web", 9 * time.Minute, 0.03, 1},
		{"e2e / smoke", 15 * time.Minute, 0.06, 0.5}, {"docs", 2 * time.Minute, 0.01, 0.3},
		{"security / scan", 4 * time.Minute, 0.01, 1},
	}
	for shard := 1; len(stages) < checkJobs-1; shard++ {
		stages = append(stages, checkStage{fmt.Sprintf("test / shard-%02d", shard), 6 * time.Minute, 0.01, 1})
	}
	return stages
}()

func Settings() delivery.DeliverySettings {
	return delivery.DeliverySettings{
		DeployRepo: repos[0], DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{productionJob}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: authors, ExcludedRepos: []string{},
		StagingE2EJobName: new(stagingE2EJob), StagingApplyJobName: new(stagingApplyJob), PRChecksRollupJobName: new(rollupJob),
	}
}

type plannedPR struct {
	repo           string
	number         int
	created        time.Time
	merged         time.Time
	firstCommit    *time.Time
	author         string
	additions      int32
	deletions      int32
	rework         bool
	issue          string
	session        string
	mergeCommitSHA string
}

type plannedRun struct {
	kind     delivery.DeliveryRunKind
	created  time.Time
	prNumber int
	draw     uint64
}

type deliveryRow struct {
	id         int64
	kind       delivery.DeliveryRunKind
	prNumber   *int32
	sha        string
	headAt     time.Time
	started    time.Time
	created    time.Time
	completed  *time.Time
	conclusion *string
	branch     string
	event      string
	jobs       []jobRow
}

type jobRow struct {
	name       string
	started    time.Time
	completed  *time.Time
	conclusion *string
}

func sha(rng *rand.Rand) string {
	return fmt.Sprintf("%016x%016x%08x", rng.Uint64(), rng.Uint64(), rng.Uint32())
}

func within(rng *rand.Rand, span time.Duration) time.Duration {
	return time.Duration(rng.Int64N(int64(span/time.Second))) * time.Second
}

func between(rng *rand.Rand, low, high time.Duration) time.Duration {
	return low + time.Duration(rng.Int64N(int64((high-low)/time.Second)+1))*time.Second
}

func planPullRequests(spec Spec, history infraHistory) []plannedPR {
	rng := newRand(spec.Seed, "pull requests")
	count := spec.scaled(pullRequests, 3)
	start := spec.Now.Add(-runDays * 24 * time.Hour)
	opened := make([]time.Time, len(history.issues))
	for i, issue := range history.issues {
		opened[i] = issue.opened
	}
	prs := make([]plannedPR, count)
	for i := range prs {
		pr := &prs[i]
		switch u := rng.Float64(); {
		case u < 0.6:
			pr.repo = repos[0]
		case u < 0.85:
			pr.repo = repos[1]
		default:
			pr.repo = repos[2]
		}
		pr.merged = start.Add(within(rng, runDays*24*time.Hour))
		pr.created = pr.merged.Add(-min(max(lasting(rng, 70*time.Minute, 1.1), 3*time.Minute), 5*24*time.Hour))
		if rng.Float64() >= 0.1 {
			pr.firstCommit = new(pr.created.Add(-between(rng, 10*time.Minute, 8*time.Hour)))
		}
		pr.author, pr.mergeCommitSHA = authors[rng.IntN(len(authors))], sha(rng)
		pr.additions, pr.deletions = int32(1+rng.IntN(400)), int32(rng.IntN(200))
		pr.rework = rng.Float64() < reworkShare
		pr.session = fmt.Sprintf("s-helper-%02d", rng.IntN(helperSessions))
		if rng.Float64() < 0.85 {
			last := sort.Search(len(opened), func(i int) bool { return opened[i].After(pr.created) })
			first := sort.Search(len(opened), func(i int) bool { return !opened[i].Before(pr.created.Add(-14 * 24 * time.Hour)) })
			for try := 0; try < 8 && last > first; try++ {
				issue := history.issues[first+rng.IntN(last-first)]
				if issue.closed == nil || !issue.closed.Before(pr.merged) {
					pr.issue, pr.session = issue.key, "s-implementer-"+issue.key
					break
				}
			}
		}
	}
	slices.SortStableFunc(prs, func(a, b plannedPR) int {
		return cmp.Or(a.created.Compare(b.created), a.merged.Compare(b.merged), cmp.Compare(a.repo, b.repo))
	})
	next := map[string]int{}
	for i := range prs {
		next[prs[i].repo]++
		prs[i].number = next[prs[i].repo]
	}
	return prs
}

func (s Spec) dailyRuns() (deploys, checks int) {
	rate := 1
	if s.TenTimes {
		rate = 10
	}
	return s.scaled(deployRuns, 1) * rate, s.scaled(checkRuns, 1) * rate
}

func planRuns(spec Spec, prs []plannedPR) []plannedRun {
	rng := newRand(spec.Seed, "runs")
	deploys, checks := spec.dailyRuns()
	start := spec.Now.Add(-runDays * 24 * time.Hour)
	var deployPRs []plannedPR
	for _, pr := range prs {
		if pr.repo == repos[0] {
			deployPRs = append(deployPRs, pr)
		}
	}
	slices.SortStableFunc(deployPRs, func(a, b plannedPR) int { return a.merged.Compare(b.merged) })
	var runs []plannedRun
	for day := range runDays {
		from := start.AddDate(0, 0, day)
		for range deploys {
			runs = append(runs, plannedRun{kind: delivery.DeliveryRunKindDeploy, created: from.Add(within(rng, 24*time.Hour)), draw: rng.Uint64()})
		}
		for range checks {
			created := from.Add(within(rng, 24*time.Hour))
			low := sort.Search(len(deployPRs), func(i int) bool { return !deployPRs[i].merged.Before(created.Add(-72 * time.Hour)) })
			high := sort.Search(len(deployPRs), func(i int) bool { return deployPRs[i].merged.After(created.Add(72 * time.Hour)) })
			number := 1
			if high > low {
				number = deployPRs[low+rng.IntN(high-low)].number
			} else if len(deployPRs) > 0 {
				number = deployPRs[rng.IntN(len(deployPRs))].number
			}
			runs = append(runs, plannedRun{kind: delivery.DeliveryRunKindPRChecks, created: created, prNumber: number, draw: rng.Uint64()})
		}
	}
	slices.SortStableFunc(runs, func(a, b plannedRun) int { return a.created.Compare(b.created) })
	return runs
}

func (run plannedRun) build(spec Spec, id int64) deliveryRow {
	rng := rand.New(rand.NewPCG(spec.Seed, run.draw))
	row := deliveryRow{id: id, kind: run.kind, sha: sha(rng), created: run.created}
	var jobs []jobRow
	var last time.Time
	conclusion := string(delivery.DeliveryRunConclusionSuccess)
	if run.kind == delivery.DeliveryRunKindDeploy {
		row.branch, row.event = "main", "push"
		row.headAt = run.created.Add(-between(rng, 10*time.Second, 3*time.Minute))
		row.started = run.created.Add(between(rng, 5*time.Second, time.Minute))
		jobs, conclusion, last = deployJobsOf(rng, row.started)
	} else {
		row.prNumber = new(int32(run.prNumber))
		row.branch, row.event = fmt.Sprintf("feature/%d", run.prNumber), "pull_request"
		row.headAt = run.created.Add(-between(rng, time.Minute, 30*time.Minute))
		row.started = run.created.Add(between(rng, 0, 30*time.Second))
		jobs, conclusion, last = checkJobsOf(rng, row.started)
	}
	completed := last.Add(between(rng, 3*time.Second, 15*time.Second))
	finished := completed.Before(spec.Now)
	for _, job := range jobs {
		if !job.started.Before(spec.Now) {
			finished = false
			continue
		}
		if !job.completed.Before(spec.Now) {
			job.completed, job.conclusion, finished = nil, nil, false
		}
		row.jobs = append(row.jobs, job)
	}
	if finished {
		row.completed, row.conclusion = &completed, &conclusion
	}
	return row
}

func finishedJob(name string, started, completed time.Time, conclusion delivery.DeliveryJobConclusion) jobRow {
	return jobRow{name: name, started: started, completed: &completed, conclusion: new(string(conclusion))}
}

func deployJobsOf(rng *rand.Rand, started time.Time) ([]jobRow, string, time.Time) {
	failed, cancelled, timedOut := -1, -1, false
	switch u := rng.Float64(); {
	case u < 0.04:
		failed = buildStage
	case u < 0.07:
		failed = stagingApplyStage
	case u < 0.15:
		failed, timedOut = stagingE2EStage, rng.Float64() < 0.25
	case u < 0.20:
		failed = productionStage
	case u < 0.23:
		cancelled = stagingE2EStage
	case u < 0.26:
		cancelled = productionStage
	}
	conclusion := delivery.DeliveryRunConclusionSuccess
	jobs := make([]jobRow, 0, len(deployStages))
	at := started.Add(between(rng, 5*time.Second, 20*time.Second))
	stopped := false
	for stage, step := range deployStages {
		if stopped {
			jobs = append(jobs, finishedJob(step.name, at, at, delivery.DeliveryJobConclusionSkipped))
			continue
		}
		begun := at.Add(between(rng, 2*time.Second, 20*time.Second))
		took := max(lasting(rng, step.median, 0.3).Round(time.Second), time.Second)
		switch stage {
		case cancelled:
			at = begun.Add(time.Duration(float64(took) * (0.2 + 0.6*rng.Float64())).Round(time.Second))
			jobs = append(jobs, finishedJob(step.name, begun, at, delivery.DeliveryJobConclusionCancelled))
			conclusion, stopped = delivery.DeliveryRunConclusionCancelled, true
		case failed:
			result := delivery.DeliveryJobConclusionFailure
			at = begun.Add(time.Duration(float64(took) * (0.3 + 0.7*rng.Float64())).Round(time.Second))
			if timedOut {
				result, at = delivery.DeliveryJobConclusionTimedOut, begun.Add(45*time.Minute)
			}
			jobs = append(jobs, finishedJob(step.name, begun, at, result))
			conclusion, stopped = delivery.DeliveryRunConclusionFailure, true
		default:
			at = begun.Add(took)
			jobs = append(jobs, finishedJob(step.name, begun, at, delivery.DeliveryJobConclusionSuccess))
		}
	}
	return jobs, string(conclusion), at
}

func checkJobsOf(rng *rand.Rand, started time.Time) ([]jobRow, string, time.Time) {
	jobs := make([]jobRow, 0, checkJobs)
	last, anyFailed := started, false
	for _, check := range checkStages {
		begun := started.Add(between(rng, 0, 90*time.Second))
		if rng.Float64() >= check.runs {
			jobs = append(jobs, finishedJob(check.name, begun, begun, delivery.DeliveryJobConclusionSkipped))
			continue
		}
		took := max(lasting(rng, check.median, 0.35).Round(time.Second), time.Second)
		result, ended := delivery.DeliveryJobConclusionSuccess, begun.Add(took)
		if rng.Float64() < check.fails {
			anyFailed = true
			result, ended = delivery.DeliveryJobConclusionFailure, begun.Add(time.Duration(float64(took)*(0.3+0.7*rng.Float64())).Round(time.Second))
		}
		jobs = append(jobs, finishedJob(check.name, begun, ended, result))
		if ended.After(last) {
			last = ended
		}
	}
	conclusion := delivery.DeliveryRunConclusionSuccess
	if rng.Float64() < 0.05 {
		stop := started.Add(time.Duration(float64(last.Sub(started)) * (0.1 + 0.8*rng.Float64())).Round(time.Second))
		for i, job := range jobs {
			if *job.conclusion == string(delivery.DeliveryJobConclusionSkipped) || !job.completed.After(stop) {
				continue
			}
			jobs[i] = finishedJob(job.name, earlier(job.started, stop), stop, delivery.DeliveryJobConclusionCancelled)
		}
		jobs = append(jobs, finishedJob(rollupJob, stop, stop, delivery.DeliveryJobConclusionCancelled))
		return jobs, string(delivery.DeliveryRunConclusionCancelled), stop
	}
	begun := last.Add(between(rng, 2*time.Second, 10*time.Second))
	result := delivery.DeliveryJobConclusionSuccess
	if anyFailed {
		conclusion, result = delivery.DeliveryRunConclusionFailure, delivery.DeliveryJobConclusionFailure
	}
	last = begun.Add(between(rng, 3*time.Second, 15*time.Second))
	jobs = append(jobs, finishedJob(rollupJob, begun, last, result))
	return jobs, string(conclusion), last
}

type jobSource struct {
	spec   Spec
	runs   []plannedRun
	run    int
	jobs   []jobRow
	id     int64
	at     int
	values []any
}

func (s *jobSource) Next() bool {
	for s.at >= len(s.jobs) {
		if s.run >= len(s.runs) {
			return false
		}
		s.id = firstRunID + int64(s.run)
		s.jobs, s.at = s.runs[s.run].build(s.spec, s.id).jobs, 0
		s.run++
	}
	s.at++
	return true
}

func (s *jobSource) Values() ([]any, error) {
	job := s.jobs[s.at-1]
	s.values = append(s.values[:0], repos[0], s.id, job.name, job.started, job.completed, job.conclusion)
	return s.values, nil
}

func (s *jobSource) Err() error { return nil }

func writeDelivery(ctx context.Context, pool *store.Pool, spec Spec, history infraHistory) error {
	if _, err := delivery.PutSettings(ctx, pool, Settings(), actor); err != nil {
		return fmt.Errorf("write the delivery settings: %w", err)
	}
	prs := planPullRequests(spec, history)
	runs := planRuns(spec, prs)
	held, err := existingTables(ctx, pool, []string{"pull_request_deploys", "delivery_job_observations"})
	if err != nil {
		return err
	}
	observed := slices.Contains(held, "delivery_job_observations")
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the delivery history: %w", err)
	}
	defer tx.Rollback(ctx)
	triggers := [][2]string{
		{"delivery_pull_requests", "delivery_pull_requests_changed"},
		{"delivery_runs", "delivery_runs_changed"},
		{"delivery_run_jobs", "delivery_run_jobs_changed"},
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, `alter table `+trigger[0]+` disable trigger `+trigger[1]); err != nil {
			return fmt.Errorf("turn %s off for the load: %w", trigger[1], err)
		}
	}
	prRows := make([][]any, len(prs))
	for i, pr := range prs {
		short := pr.repo[len("acme/"):]
		title := fmt.Sprintf("Change %d to %s", pr.number, short)
		titleKeys := []string{}
		var issue *string
		if pr.issue != "" {
			title, titleKeys, issue = pr.issue+": "+title, []string{pr.issue}, &pr.issue
		}
		url := "https://github.com/" + pr.repo + "/pull/" + strconv.Itoa(pr.number)
		prRows[i] = []any{pr.repo, int32(pr.number), title, url, pr.author, pr.created, pr.merged, pr.firstCommit,
			pr.mergeCommitSHA, pr.additions, pr.deletions, pr.rework, issue, []string{pr.session}, false,
			titleKeys, []string{}, []string{}, []string{}}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"delivery_pull_requests"}, []string{"repo", "number", "title", "url", "author",
		"created_at", "merged_at", "first_commit_at", "merge_commit_sha", "additions", "deletions", "rework", "issue_key",
		"sessions", "partial", "attribution_title_keys", "attribution_cited_issues", "attribution_branch_keys",
		"attribution_commit_keys"}, pgx.CopyFromRows(prRows)); err != nil {
		return fmt.Errorf("copy the pull requests: %w", err)
	}
	runRows := make([][]any, len(runs))
	for i, run := range runs {
		row := run.build(spec, firstRunID+int64(i))
		url := "https://github.com/" + repos[0] + "/actions/runs/" + strconv.FormatInt(row.id, 10)
		runRows[i] = []any{repos[0], row.id, string(row.kind), row.prNumber, row.sha, row.headAt, row.started, row.created,
			row.completed, row.conclusion, url, row.branch, row.event, row.completed != nil}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"delivery_runs"}, []string{"repo", "run_id", "kind", "pr_number", "head_sha",
		"head_commit_at", "started_at", "created_at", "completed_at", "conclusion", "url", "head_branch", "event",
		"jobs_complete"}, pgx.CopyFromRows(runRows)); err != nil {
		return fmt.Errorf("copy the runs: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"delivery_run_jobs"}, []string{"repo", "run_id", "name", "started_at",
		"completed_at", "conclusion"}, &jobSource{spec: spec, runs: runs}); err != nil {
		return fmt.Errorf("copy the run jobs: %w", err)
	}
	if observed {
		if _, err := tx.Exec(ctx, `
			insert into delivery_job_observations (repo, run_id, name, listing_attempt, started_at, completed_at, conclusion)
			select j.repo, j.run_id, j.name, 1, j.started_at, j.completed_at, j.conclusion
			from delivery_run_jobs j
			join delivery_runs r on r.repo = j.repo and r.run_id = j.run_id
			where j.repo = $1 and r.kind = 'deploy'`, repos[0]); err != nil {
			return fmt.Errorf("observe the deploy runs' jobs: %w", err)
		}
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, `alter table `+trigger[0]+` enable trigger `+trigger[1]); err != nil {
			return fmt.Errorf("turn %s on again: %w", trigger[1], err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the delivery history: %w", err)
	}
	if !slices.Contains(held, "pull_request_deploys") {
		return nil
	}
	if observed {
		if _, err := delivery.RecordProductionDeploys(ctx, pool, events.NewBroker(), Settings()); err != nil {
			return fmt.Errorf("record the history's deploys: %w", err)
		}
	} else if err := recordDeploysAsBefore(ctx, pool); err != nil {
		return err
	}
	if _, err := linearhistory.ShipLinearly(ctx, pool, Settings()); err != nil {
		return fmt.Errorf("attribute the history's pull requests to their deploys: %w", err)
	}
	return nil
}

func recordDeploysAsBefore(ctx context.Context, pool *store.Pool) error {
	recordedBy, err := json.Marshal(delivery.DeployedEventActor)
	if err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `
		insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
		select r.repo, 'delivery', r.head_sha, job.completed_at, 'delivery_run', r.run_id, r.run_attempt, r.url, $3::jsonb, job.completed_at, now()
		from delivery_runs r
		join lateral (select j.completed_at from delivery_run_jobs j
			where j.repo = r.repo and j.run_id = r.run_id and j.name = any($2) and j.conclusion = $4 and j.completed_at is not null
			order by j.completed_at, j.name limit 1) job on true
		where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'`,
		repos[0], Settings().ProductionJobNames, recordedBy, string(delivery.DeliveryJobConclusionSuccess)); err != nil {
		return fmt.Errorf("record the history's deploys as a build before the job observations: %w", err)
	}
	return nil
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
