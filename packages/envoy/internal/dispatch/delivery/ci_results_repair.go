package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const CIResultsRetention = 7 * 24 * time.Hour

const CIResultsRerunLimit = 30 * 24 * time.Hour

const CIResultsRunTimeLimit = 35 * 24 * time.Hour

const CIResultsSweepReach = CIResultsRerunLimit + CIResultsRunTimeLimit + CIResultsRetention

const CIResultsRecentReach = time.Hour

const CIResultsReadsPerPass = 100

const CIResultsSweepInterval = 24 * time.Hour

const CIResultsQueueLimit = 24 * time.Hour

const CIResultsRequestPace = 500 * time.Millisecond

const ciResultsRunsPerWindow = 10

var ciResultsPaths = [...]string{contracts.CIResultsPushPath, contracts.CIResultsPath}

var (
	errRunsEnded  = errors.New("the CI-results repair pass ended in a listing of CI-results runs")
	errRunsCapped = errors.New("the CI-results repair pass read as many CI-results runs as one pass reads")
)

type CIResultsRepair struct {
	Pool      *store.Pool
	GitHub    *githubapp.Client
	Limits    *ratelimit.Store
	CIResults *CIResults
	Logger    *slog.Logger
	Pace      time.Duration

	now                      func() time.Time
	passClock                clock.Clock
	appCheckedAt             time.Time
	ciRuns                   map[ciRunsKey]ciRunsListing
	queuedJobs               map[specresults.RunKey]jobsAnswer
	recentSince, recentUntil time.Time
}

func NewCIResultsRepair(pool *store.Pool, github *githubapp.Client) *CIResultsRepair {
	return &CIResultsRepair{
		Pool:      pool,
		GitHub:    github,
		Limits:    ratelimit.New(pool),
		CIResults: NewCIResults(pool, github),
		Logger:    slog.Default(),
		Pace:      CIResultsRequestPace,
	}
}

type ciRunsKey struct {
	repository, path string
}

type ciRunsListing struct {
	from, resume, sweptAt time.Time
	recent                bool
}

type ciResultsRepository struct {
	project, owner, name string
}

type ciResultsCounts struct {
	deadline      bool
	runCalls      int
	runPages      int
	runsListed    int
	runsRead      int
	runsRecorded  int
	runsRefused   int
	runsPending   int
	runsFailed    int
	runsCapped    int
	runsAbandoned int
	runsNotFound  int
}

type ciResultsStop struct {
	scope string
	until time.Time
}

func (s *ciResultsStop) ended(where string) error {
	return fmt.Errorf("a GitHub rate limit on %s in force until %s ended the CI-results repair pass %s",
		s.scope, s.until.UTC().Format(time.RFC3339), where)
}

func (r *CIResultsRepair) pass(ctx context.Context, period time.Duration, until time.Time) {
	started := time.Now()
	var c ciResultsCounts
	if r.recentSince.IsZero() {
		r.recentSince = r.clock().Add(-period - CIResultsRecentReach)
	}
	ctx, done := r.bound(ctx, until)
	defer done()
	var at *ciResultsStop
	where := "before its first request"
	if !r.cutShort(ctx, &c) {
		if at = r.limited(ctx, githubapp.AppScope); at == nil {
			r.checkApp(ctx)
			at, where = r.readCIResultsRuns(ctx, &c)
			where = "at " + where
		}
	}
	if at != nil {
		githubreads.NoteFailure(ctx, at.ended(where))
	}
	r.report(&c, at, time.Since(started))
}

func (r *CIResultsRepair) bound(ctx context.Context, until time.Time) (context.Context, context.CancelFunc) {
	if until.IsZero() {
		return context.WithCancel(ctx)
	}
	return r.deadlineClock().WithDeadline(ctx, until)
}

func (r *CIResultsRepair) report(c *ciResultsCounts, at *ciResultsStop, took time.Duration) {
	attrs := []any{"rate_limited", at != nil}
	if at != nil {
		attrs = append(attrs, "rate_limit_scope", at.scope, "rate_limit_until", at.until.UTC().Format(time.RFC3339))
	}
	attrs = append(attrs,
		"deadline_reached", c.deadline,
		"duration", took.String(),
		"ci_results_run_pages", c.runPages,
		"ci_results_runs_listed", c.runsListed,
		"ci_results_runs_read", c.runsRead,
		"ci_results_runs_recorded", c.runsRecorded,
		"ci_results_runs_refused", c.runsRefused,
		"ci_results_runs_pending", c.runsPending,
		"ci_results_runs_failed", c.runsFailed,
		"ci_results_runs_capped", c.runsCapped,
		"ci_results_runs_abandoned", c.runsAbandoned,
		"ci_results_runs_not_found", c.runsNotFound)
	r.Logger.Info("dispatch: CI-results repair pass", attrs...)
}

func (r *CIResultsRepair) readCIResultsRuns(ctx context.Context, c *ciResultsCounts) (*ciResultsStop, string) {
	if r.CIResults == nil {
		return nil, ""
	}
	defaults, err := r.projectDefaults(ctx)
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("dispatch: CI-results repair read no default repositories to list the CI-results runs of", "error", err)
		}
		return nil, ""
	}
	until := r.clock()
	var repositories []ciResultsRepository
	for _, repository := range defaults {
		projects, err := specresults.DefaultRepositoryProjects(ctx, r.Pool, repository)
		if err != nil {
			if !r.cutShort(ctx, c) {
				r.Logger.Warn("dispatch: CI-results repair read no projects to read the CI-results runs of a repository for", "repository", repository, "error", err)
			}
			break
		}
		if len(projects) == 0 {
			continue
		}
		owner, name, err := refs.SplitGitHubRepo(repository)
		if err != nil {
			r.Logger.Warn("dispatch: CI-results repair lists no CI-results runs of a repository whose name GitHub does not allow", "repository", repository, "error", err)
			continue
		}
		repositories = append(repositories, ciResultsRepository{project: projects[0], owner: owner, name: name})
	}
	listings := [...]func(ctx context.Context, c *ciResultsCounts, project, owner, name, path string, until time.Time) (*ciResultsStop, string, bool){r.readRecentRuns, r.readRunsOf}
	for _, list := range listings {
		for _, repository := range repositories {
			for _, path := range ciResultsPaths {
				if c.runsRead >= CIResultsReadsPerPass {
					return nil, ""
				}
				if at, where, ended := list(ctx, c, repository.project, repository.owner, repository.name, path, until); ended {
					return at, where
				}
			}
		}
	}
	return nil, ""
}

func (r *CIResultsRepair) readRecentRuns(ctx context.Context, c *ciResultsCounts, project, owner, name, path string, until time.Time) (at *ciResultsStop, where string, ended bool) {
	repository := owner + "/" + name
	key := ciRunsKey{repository: repository, path: path}
	if r.ciRuns[key].recent {
		return nil, "", false
	}
	if r.recentUntil.IsZero() {
		r.recentUntil = until
	}
	finished, at, where, ended := r.listRuns(ctx, c, project, owner, name, key, r.recentSince, r.recentUntil,
		"the listing of the recent "+path+" runs of "+repository, "dispatch: CI-results repair listed no recent CI-results runs of a workflow", nil)
	if finished {
		r.recentListed(key)
	}
	return at, where, ended
}

func (r *CIResultsRepair) recentListed(key ciRunsKey) {
	state := r.ciRuns[key]
	state.recent = true
	remember(&r.ciRuns, key, state)
}

func (r *CIResultsRepair) readRunsOf(ctx context.Context, c *ciResultsCounts, project, owner, name, path string, until time.Time) (at *ciResultsStop, where string, ended bool) {
	repository := owner + "/" + name
	key := ciRunsKey{repository: repository, path: path}
	state := r.ciRuns[key]
	ordinary := laterOf(state.from, until.Add(-CIResultsRetention))
	sweep := !state.resume.IsZero() || state.sweptAt.IsZero() || until.Sub(state.sweptAt) >= CIResultsSweepInterval
	since := ordinary
	if sweep {
		since = laterOf(state.resume, until.Add(-CIResultsSweepReach))
	}
	windowStart := since
	_, at, where, ended = r.listRuns(ctx, c, project, owner, name, key, since, until,
		"the listing of the "+path+" runs of "+repository, "dispatch: CI-results repair listed no CI-results runs of a workflow",
		func(windowUntil, open time.Time) {
			r.advance(key, since, open, windowStart)
			if sweep {
				sweep = !r.sweepTo(key, ordinary, open, windowUntil, until)
			}
			windowStart = windowUntil
		})
	return at, where, ended
}

func (r *CIResultsRepair) listRuns(ctx context.Context, c *ciResultsCounts, project, owner, name string, key ciRunsKey, since, until time.Time, listing, warning string, afterWindow func(windowUntil, open time.Time)) (finished bool, at *ciResultsStop, where string, ended bool) {
	var open time.Time
	capped := c.runsCapped
	err := ListWorkflowRuns(ctx, r.deadlineClock(), r.GitHub, owner, name, key.path, since, until, ciResultsRunsPerWindow, func() error {
		if r.cutShort(ctx, c) {
			ended = true
			return errRunsEnded
		}
		if limit := r.limited(ctx, githubapp.AppScope); limit != nil {
			at, where, ended = limit, listing, true
			return errRunsEnded
		}
		r.pace(ctx, c)
		c.runCalls++
		c.runPages++
		return nil
	}, func(windowUntil time.Time, runs []FetchedRun) error {
		slices.SortStableFunc(runs, func(a, b FetchedRun) int { return a.CreatedAt.Compare(b.CreatedAt) })
		for _, run := range runs {
			runKey := specresults.RunKey{Repository: key.repository, RunID: run.RunID, Attempt: latestAttempt(run)}
			if run.Status != "completed" {
				abandoned, limit, runWhere, stopped := r.abandonedRun(ctx, c, owner, name, runKey, run)
				if stopped {
					at, where, ended = limit, runWhere, true
					return errRunsEnded
				}
				if !abandoned {
					open = earlierOf(open, run.CreatedAt)
				}
				continue
			}
			c.runsListed++
			done, limit, runWhere, stopped := r.readRun(ctx, c, project, runKey)
			if stopped {
				at, where, ended = limit, runWhere, true
				return errRunsEnded
			}
			if !done {
				open = earlierOf(open, run.CreatedAt)
			}
		}
		if afterWindow != nil {
			afterWindow(windowUntil, open)
		}
		if c.runsCapped > capped {
			return errRunsCapped
		}
		return nil
	})
	if err == nil || errors.Is(err, errRunsEnded) || errors.Is(err, errRunsCapped) {
		return err == nil, at, where, ended
	}
	if limit := r.stopAt(err, githubapp.AppScope); limit != nil {
		return false, limit, listing, true
	}
	if r.cutShort(ctx, c) {
		return false, nil, "", true
	}
	if noRunsListed(err) {
		return true, nil, "", false
	}
	githubreads.NoteFailure(ctx, err)
	r.Logger.Warn(warning, "repository", key.repository, "path", key.path, "error", err)
	return false, nil, "", false
}

func (r *CIResultsRepair) advance(key ciRunsKey, since, open, windowStart time.Time) {
	from := windowStart
	if !open.IsZero() {
		from = open
	}
	from = laterOf(from, since)
	if state := r.ciRuns[key]; from.After(state.from) {
		state.from = from
		remember(&r.ciRuns, key, state)
	}
}

func (r *CIResultsRepair) sweepTo(key ciRunsKey, ordinary, open, windowUntil, now time.Time) (finished bool) {
	resume := windowUntil
	if !open.IsZero() {
		resume = open
	}
	state := r.ciRuns[key]
	if finished = !resume.Before(ordinary); finished {
		state.resume, state.sweptAt = time.Time{}, now
	} else {
		state.resume = resume
	}
	remember(&r.ciRuns, key, state)
	return finished
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlierOf(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func noRunsListed(err error) bool {
	var status *githubapp.StatusError
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.As(err, &status) && status.Status == http.StatusNotFound
}

func (r *CIResultsRepair) readRun(ctx context.Context, c *ciResultsCounts, project string, key specresults.RunKey) (finished bool, at *ciResultsStop, where string, stopped bool) {
	_, found, err := specresults.ReadOf(ctx, r.Pool, key)
	switch {
	case err != nil:
		if r.cutShort(ctx, c) {
			return false, nil, "", true
		}
		c.runsFailed++
		r.Logger.Warn("dispatch: CI-results repair did not read whether a CI-results run's read is recorded",
			"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "error", err)
		return false, nil, "", false
	case found:
		return true, nil, "", false
	case c.runsRead >= CIResultsReadsPerPass:
		c.runsCapped++
		return false, nil, "", false
	}
	run := fmt.Sprintf("run %d attempt %d of %s", key.RunID, key.Attempt, key.Repository)
	if r.cutShort(ctx, c) {
		return false, nil, "", true
	}
	if at := r.limited(ctx, githubapp.AppScope); at != nil {
		return false, at, run, true
	}
	r.pace(ctx, c)
	c.runCalls++
	read, err := r.CIResults.Read(ctx, project, key)
	if err != nil {
		if at := r.stopAt(err, githubapp.AppScope); at != nil {
			return false, at, run, true
		}
		if r.cutShort(ctx, c) {
			return false, nil, "", true
		}
		c.runsRead++
		c.runsFailed++
		githubreads.NoteFailure(ctx, err)
		r.Logger.Warn("dispatch: CI-results repair did not read a CI-results run; the next pass reads it again",
			"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "project", project, "error", err)
		return false, nil, "", false
	}
	c.runsRead++
	switch read.Outcome {
	case specresults.ReadRecorded:
		c.runsRecorded++
	case specresults.ReadRefused:
		c.runsRefused++
	case CIRunPending:
		c.runsPending++
		return false, nil, "", false
	}
	return true, nil, "", false
}

func latestAttempt(run FetchedRun) int64 {
	if run.RunAttempt == nil {
		return 1
	}
	return int64(*run.RunAttempt)
}

type jobsAnswer int

const (
	jobsListed jobsAnswer = iota
	noJob
	runNotFound
)

func (a jobsAnswer) reason() string {
	if a == runNotFound {
		return "run_not_found"
	}
	return "no_job"
}

func (r *CIResultsRepair) abandonedRun(ctx context.Context, c *ciResultsCounts, owner, name string, key specresults.RunKey, run FetchedRun) (abandoned bool, at *ciResultsStop, where string, stopped bool) {
	if run.Status != "queued" || !r.clock().After(run.StartedAt.Add(CIResultsQueueLimit)) {
		return false, nil, "", false
	}
	answer, asked := r.queuedJobs[key]
	if !asked {
		jobsOf := fmt.Sprintf("the jobs of run %d attempt %d of %s", key.RunID, key.Attempt, key.Repository)
		if r.cutShort(ctx, c) {
			return false, nil, "", true
		}
		if at := r.limited(ctx, githubapp.AppScope); at != nil {
			return false, at, jobsOf, true
		}
		r.pace(ctx, c)
		c.runCalls++
		jobs, err := ListWorkflowRunAttemptJobs(ctx, r.deadlineClock(), r.GitHub, owner, name, key.RunID, int(key.Attempt))
		switch {
		case errors.Is(err, ErrRunNotFound):
			answer = runNotFound
		case err != nil:
			if at := r.stopAt(err, githubapp.AppScope); at != nil {
				return false, at, jobsOf, true
			}
			if r.cutShort(ctx, c) {
				return false, nil, "", true
			}
			c.runsFailed++
			githubreads.NoteFailure(ctx, err)
			r.Logger.Warn("dispatch: CI-results repair did not list the jobs of a CI-results run GitHub holds queued; the next pass lists them again",
				"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "error", err)
			return false, nil, "", false
		case len(jobs) == 0:
			answer = noJob
		}
		remember(&r.queuedJobs, key, answer)
		if answer != jobsListed {
			r.Logger.Warn("dispatch: CI-results repair skips a CI-results run GitHub left queued for more than a day", "reason", answer.reason(),
				"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "created_at", run.CreatedAt, "queued_since", run.StartedAt)
		}
	}
	switch answer {
	case noJob:
		c.runsAbandoned++
	case runNotFound:
		c.runsNotFound++
	default:
		return false, nil, "", false
	}
	return true, nil, "", false
}

func (r *CIResultsRepair) limited(ctx context.Context, under ...string) *ciResultsStop {
	if r.Limits == nil {
		return nil
	}
	limit, found, err := r.Limits.InForce(ctx, under...)
	if err != nil {
		r.Logger.Warn("dispatch: CI-results repair did not read the shared GitHub rate limits", "scopes", under, "error", err)
		return nil
	}
	if !found {
		return nil
	}
	return &ciResultsStop{scope: limit.Scope, until: limit.Until}
}

func (r *CIResultsRepair) stopAt(err error, scope string) *ciResultsStop {
	limited, ok := githubapp.AsRateLimit(err)
	if !ok {
		return nil
	}
	at := &ciResultsStop{scope: limited.Scope, until: r.clock().Add(limited.Wait)}
	if at.scope == "" {
		at.scope = scope
	}
	return at
}

func (r *CIResultsRepair) pace(ctx context.Context, c *ciResultsCounts) {
	if r.Pace <= 0 || c.runCalls == 0 {
		return
	}
	_ = r.deadlineClock().Sleep(ctx, r.Pace)
}

func (r *CIResultsRepair) cutShort(ctx context.Context, c *ciResultsCounts) bool {
	if ctx.Err() == nil {
		return false
	}
	c.deadline = c.deadline || errors.Is(ctx.Err(), context.DeadlineExceeded)
	return true
}

func remember[K comparable, V any](held *map[K]V, key K, value V) {
	if *held == nil {
		*held = make(map[K]V, 1)
	}
	(*held)[key] = value
}

func (r *CIResultsRepair) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *CIResultsRepair) deadlineClock() clock.Clock {
	if r.passClock != nil {
		return r.passClock
	}
	return clock.Real()
}
