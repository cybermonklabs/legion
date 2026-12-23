package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// CIResultsRetention is how far back the listing of the runs of the two CI-results workflows from
// its watermark reaches at most, the watermark's floor (readRunsOf): the 7 days each job of
// ci-results.yaml keeps its report artifact after it uploads it, past which a read of a run no
// attempt re-ran finds no report to record.
const CIResultsRetention = 7 * 24 * time.Hour

// CIResultsRerunLimit is how long after a run's creation GitHub lets it be re-run: "You can re-run
// a workflow run, all failed jobs in a workflow run, or specific jobs in a workflow run up to 30
// days after its initial run" (GitHub's Re-running workflows and jobs). The listing filters runs
// by their creation time, which a re-run keeps, and the re-run uploads a fresh report, kept
// CIResultsRetention from that upload, so a run re-run on its eighth day has a report to record
// that no listing of CIResultsRetention lists: a sweep lists it (CIResultsSweepReach).
const CIResultsRerunLimit = 30 * 24 * time.Hour

// CIResultsRunTimeLimit is the longest one attempt of a run can last: GitHub's Actions limits give
// a workflow run's run time as "35 days / workflow run. If a workflow run reaches this limit, the
// workflow run is cancelled. This period includes execution duration, and time spent on waiting
// and approval." They do not say whether a re-run attempt starts that period again, so the sweep
// takes the worst case: an attempt ends, and its jobs upload their reports, up to this long after
// it starts, a re-run started on the last day of its run's CIResultsRerunLimit among them
// (CIResultsSweepReach).
const CIResultsRunTimeLimit = 35 * 24 * time.Hour

// CIResultsSweepReach is how far back a sweep lists those runs (readRunsOf): the longest a run can
// hold a fresh report after its creation. A re-run starts up to CIResultsRerunLimit after the
// run's creation and ends up to CIResultsRunTimeLimit after it starts, and each of its jobs'
// reports is kept CIResultsRetention after its upload, so a run can hold a report to record until
// 72 days after its creation, which only a sweep lists where the attempt's workflow_run event was
// lost. A sweep of CIResultsRerunLimit alone would never list a re-run that started just before
// that limit and completed after it, and would lose one it saw running once its resume position
// fell behind that limit.
const CIResultsSweepReach = CIResultsRerunLimit + CIResultsRunTimeLimit + CIResultsRetention

// CIResultsRecentReach is how far back past one loop period before a process's first leased pass
// its recent window opens, the runs a process lists ahead of any of its sweep's older windows
// (Reconciler.recentSince and recentUntil, readRecentRuns). A restart, or the lease moving to
// another process, can lose the workflow_run event of a run, and the new process's first listing
// is a sweep of CIResultsSweepReach, oldest window first, whose newest windows the runs' share of
// a pass's bound (CIResultsShare) can leave for much later passes while a backlog of heads stands.
// An hour is longer than one Interval, the longest the process before goes between two of its own
// listings, and than the half hour ci-results.yaml lets a push run's jobs run, so a push run that
// completes around a restart is one created within it; and an hour of runs is a few pages of the
// listing.
const CIResultsRecentReach = time.Hour

// CIResultsReadsPerPass is the most CI-results runs one pass reads from GitHub (readRun): a read is
// several requests, so the first pass after a restart, which sweeps CIResultsSweepReach of runs no
// read may be recorded of, would spend the App's shared budget on them alone. A run whose read is
// recorded costs no request and is not counted. The runs the cap leaves are the next pass's: the
// watermark, and a sweep's resume position, stop at the first of them (readRunsOf).
const CIResultsReadsPerPass = 100

// CIResultsShare is how much of a pass's bound (Reconciler.PassTimeout) its heads leave to the
// CI-results runs, one part in CIResultsShare: a bound pass with a reader of the runs
// (Reconciler.CIResults) stops taking up heads once only that part of its bound is left, a minute
// of a 5-minute pass, reads the runs (readCIResultsRuns), and then takes up the heads it left in
// what remains (Pass). So a backlog of heads larger than one bound reads, which a new process's
// first passes can hold, never keeps the runs from being read, and the heads lose no time the runs
// do not use. The heads still come first: the head under way when the part begins is read whole,
// and the runs' reads then go on past their part while the bound lasts, each paced as a head's
// requests are, at most CIResultsReadsPerPass of them.
const CIResultsShare = 5

// CIResultsSweepInterval is how often a listing sweeps, starting at CIResultsSweepReach ago rather
// than at its watermark (readRunsOf): a re-run of a run keeps the run's creation time, so a later
// attempt of a run created before the watermark, whose workflow_run event was lost, is listed only
// by such a sweep, for as long as the attempt's report can be fresh. A process's first listing of
// each workflow of each repository is one, and the interval runs from the pass in which a sweep
// finished its range.
const CIResultsSweepInterval = 24 * time.Hour

// CIResultsQueueLimit is how long a listing lets an attempt of a CI-results run stay queued before
// it asks GitHub whether the attempt has any job (abandonedRun): a margin this code chooses, since
// GitHub documents no time within which it gives a queued run its jobs, and no queue limit for a
// job on its own hosted runners, which the CI-results workflows run on. The one queue limit its
// Actions limits give is a self-hosted runner's job's: "A job can be in the queue for 24 hours
// before it is automatically cancelled". An attempt still queued with no job a day after it
// started is one GitHub left so, possibly for good, and as a run not completed it would hold the
// watermark and every sweep's position at its creation until it fell out of CIResultsSweepReach.
// A younger attempt can still get its jobs, and holds the listing.
const CIResultsQueueLimit = 24 * time.Hour

const ciResultsRunsPerWindow = 10

var ciResultsPaths = [...]string{contracts.CIResultsPushPath, contracts.CIResultsPath}

var (
	errRunsEnded  = errors.New("the CI reconcile pass ended in a listing of CI-results runs")
	errRunsCapped = errors.New("the CI reconcile pass read as many CI-results runs as one pass reads")
)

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

func (r *Reconciler) readCIResultsRuns(ctx context.Context, c *counts) (*stop, string) {
	if r.CIResults == nil {
		return nil, ""
	}
	defaults, err := projectDefaults(ctx, r)
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile read no default repositories to list the CI-results runs of", "error", err)
		}
		return nil, ""
	}
	until := r.clock()
	var repositories []ciResultsRepository
	for _, repository := range defaults {
		projects, err := specresults.DefaultRepositoryProjects(ctx, r.Pool, repository)
		if err != nil {
			if !r.cutShort(ctx, c) {
				r.Logger.Warn("ci reconcile read no projects to read the CI-results runs of a repository for", "repository", repository, "error", err)
			}
			break
		}
		if len(projects) == 0 {
			continue
		}
		owner, name, err := refs.SplitGitHubRepo(repository)
		if err != nil {
			r.Logger.Warn("ci reconcile lists no CI-results runs of a repository whose name GitHub does not allow", "repository", repository, "error", err)
			continue
		}
		repositories = append(repositories, ciResultsRepository{project: projects[0], owner: owner, name: name})
	}
	listings := [...]func(ctx context.Context, c *counts, project, owner, name, path string, until time.Time) (*stop, string, bool){r.readRecentRuns, r.readRunsOf}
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

func (r *Reconciler) readRecentRuns(ctx context.Context, c *counts, project, owner, name, path string, until time.Time) (at *stop, where string, ended bool) {
	repository := owner + "/" + name
	key := ciRunsKey{repository: repository, path: path}
	if r.ciRuns[key].recent {
		return nil, "", false
	}
	if r.recentUntil.IsZero() {
		r.recentUntil = until
	}
	finished, at, where, ended := r.listRuns(ctx, c, project, owner, name, key, r.recentSince, r.recentUntil,
		"the listing of the recent "+path+" runs of "+repository, "ci reconcile listed no recent CI-results runs of a workflow", nil)
	if finished {
		r.recentListed(key)
	}
	return at, where, ended
}

func (r *Reconciler) recentListed(key ciRunsKey) {
	state := r.ciRuns[key]
	state.recent = true
	remember(&r.ciRuns, key, state)
}

func (r *Reconciler) readRunsOf(ctx context.Context, c *counts, project, owner, name, path string, until time.Time) (at *stop, where string, ended bool) {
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
		"the listing of the "+path+" runs of "+repository, "ci reconcile listed no CI-results runs of a workflow",
		func(windowUntil, open time.Time) {
			r.advance(key, since, open, windowStart)
			if sweep {
				sweep = !r.sweepTo(key, ordinary, open, windowUntil, until)
			}
			windowStart = windowUntil
		})
	return at, where, ended
}

func (r *Reconciler) listRuns(ctx context.Context, c *counts, project, owner, name string, key ciRunsKey, since, until time.Time, listing, warning string, afterWindow func(windowUntil, open time.Time)) (finished bool, at *stop, where string, ended bool) {
	var open time.Time
	capped := c.runsCapped
	err := delivery.ListWorkflowRuns(ctx, r.deadlineClock(), r.GitHub, owner, name, key.path, since, until, ciResultsRunsPerWindow, func() error {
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
	}, func(windowUntil time.Time, runs []delivery.FetchedRun) error {
		slices.SortStableFunc(runs, func(a, b delivery.FetchedRun) int { return a.CreatedAt.Compare(b.CreatedAt) })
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

func (r *Reconciler) advance(key ciRunsKey, since, open, windowStart time.Time) {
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

func (r *Reconciler) sweepTo(key ciRunsKey, ordinary, open, windowUntil, now time.Time) (finished bool) {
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

func (r *Reconciler) readRun(ctx context.Context, c *counts, project string, key specresults.RunKey) (finished bool, at *stop, where string, stopped bool) {
	_, found, err := specresults.ReadOf(ctx, r.Pool, key)
	switch {
	case err != nil:
		if r.cutShort(ctx, c) {
			return false, nil, "", true
		}
		c.runsFailed++
		r.Logger.Warn("ci reconcile did not read whether a CI-results run's read is recorded",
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
		r.Logger.Warn("ci reconcile did not read a CI-results run; the next pass reads it again",
			"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "project", project, "error", err)
		return false, nil, "", false
	}
	c.runsRead++
	switch read.Outcome {
	case specresults.ReadRecorded:
		c.runsRecorded++
	case specresults.ReadRefused:
		c.runsRefused++
	case delivery.CIRunPending:
		c.runsPending++
		return false, nil, "", false
	}
	return true, nil, "", false
}

func latestAttempt(run delivery.FetchedRun) int64 {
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

func (r *Reconciler) abandonedRun(ctx context.Context, c *counts, owner, name string, key specresults.RunKey, run delivery.FetchedRun) (abandoned bool, at *stop, where string, stopped bool) {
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
		jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, r.deadlineClock(), r.GitHub, owner, name, key.RunID, int(key.Attempt))
		switch {
		case errors.Is(err, delivery.ErrRunNotFound):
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
			r.Logger.Warn("ci reconcile did not list the jobs of a CI-results run GitHub holds queued; the next pass lists them again",
				"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "error", err)
			return false, nil, "", false
		case len(jobs) == 0:
			answer = noJob
		}
		remember(&r.queuedJobs, key, answer)
		if answer != jobsListed {
			r.Logger.Warn("ci reconcile skips a CI-results run GitHub left queued for more than a day", "reason", answer.reason(),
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
