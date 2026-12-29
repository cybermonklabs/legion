package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specresults"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

// CIResultsRecentReach is how far back past one loop period before a process's first repair pass
// its recent window opens, the runs a process lists ahead of any of its sweep's older windows
// (CIResultsRepair.recentSince and recentUntil, readRecentRuns). A restart, or the delivery
// reconcile's lease moving to another process, can lose the workflow_run event of a run, and the
// new process's first listing is a sweep of CIResultsSweepReach, oldest window first, whose newest
// windows the repair's share of a pass (CIResultsShare) and CIResultsReadsPerPass can leave for
// much later passes. An hour is longer than one ReconcileInterval, the longest the process before
// goes between two of its own listings, and than the half hour ci-results.yaml lets a push run's
// jobs run, so a push run that completes around a restart is one created within it; and an hour of
// runs is a few pages of the listing.
const CIResultsRecentReach = time.Hour

// CIResultsReadsPerPass is the most CI-results runs one pass reads from GitHub (readRun): a read is
// several requests, so the first pass after a restart, which sweeps CIResultsSweepReach of runs no
// read may be recorded of, would spend the App's shared budget on them alone. A run whose read is
// recorded costs no request and is not counted. The runs the cap leaves are the next pass's: the
// watermark, and a sweep's resume position, stop at the first of them (readRunsOf).
const CIResultsReadsPerPass = 100

// CIResultsPagesPerPass is how many listing pages one pass asks GitHub for before it starts no
// further listing window (listRuns), recent listings and sweeps together. The cap ends a listing
// only between windows: once a listing asks for a page, the halvings and pages that lead to its
// next window all reach it, so a listing whose next window holds many runs created in one second
// finishes that window and moves on rather than asking for the same pages each pass. A deadline or
// a GitHub rate limit can still end it inside a window. The longest way down to a window is 22
// halvings of a sweep's CIResultsSweepReach to a window shorter than 2 seconds and that
// window's 20 pages of 50 (githubResultCap runs), so a pass asks for at most CIResultsPagesPerPass
// + 41 pages; a window of up to 50 runs is one page. A sweep of CIResultsSweepReach can be tens of
// thousands of runs, and a pass would otherwise spend its whole share of the pass's bound on
// listing pages; with the cap, each of the delivery reconcile's 12 passes an hour asks for
// CIResultsPagesPerPass listing pages, and what is left of one way down to a window, at most. The
// cap counts pages, not requests: a page GitHub answers 502 or 504, or does not answer in time, is
// asked again, up to githubPageAttempts times in all, so the listing requests of a pass are at
// most githubPageAttempts times its pages. The pages the cap leaves are the next pass's: a recent
// listing goes on from the end of the last window it finished, a sweep from its own position, and
// the watermark from the last window the pass finished. A pass the cap ends makes the next pass
// start at the repository the cap stopped at, which then has the whole cap, or at the one after it
// where it was already the first of its pass, so within as many capped passes as there are default
// repositories, each one is either listed whole or starts a pass.
const CIResultsPagesPerPass = 20

// CIResultsMissingWorkflowWait is how long a pass leaves a repository's listing of one CI-results
// workflow unasked after GitHub answered it 404, the workflow or the App's installation missing
// from the repository, and after the read of the workflow's state ahead of the listing found it
// other than active, answered 404 or found no installation (readState). GitHub answers the read of
// a workflow whose file the repository deleted, or that a person or GitHub disabled, 200 with its
// state (deleted, disabled_fork, disabled_inactivity, disabled_manually), and lists its runs a page
// at a time though no new run can come of it. It is also how long a state read lasts: a listing
// reads its workflow's state again once the last read is this old. A repository that adds the
// workflow, or enables it, is listed again within it. Its runs' workflow_run events still reach
// the intake meanwhile, and the sweep, which reaches back CIResultsSweepReach, lists any run the
// repair should read once the wait ends. An hour is the period at which a pass already checks which
// default repositories the App is missing from (AppCheckInterval).
const CIResultsMissingWorkflowWait = time.Hour

// CIResultsStateProbeTimeout is how long a pass waits for GitHub's answer to one read of a
// CI-results workflow's state (readState). The read fails open: one GitHub does not answer in time,
// or answers with a failure, lists the workflow as it would with no read of its state, under the
// pass's own bound, and the next pass reads the state again; a read held back costs the pass's
// listings this much time and no more.
const CIResultsStateProbeTimeout = 5 * time.Second

// CIResultsStateProbeBudget is the most time one pass spends on reads of CI-results workflows'
// states, all of them together (readState): once it has passed, the pass lists each workflow whose
// state it has not read as it would with no read of it, and the next pass reads the states then.
// Three reads that each wait CIResultsStateProbeTimeout leave the listings most of the repair's
// share of a deployment's pass, a minute.
const CIResultsStateProbeBudget = 15 * time.Second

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

// CIResultsRequestPace is the pause a pass leaves between two requests to GitHub
// (CIResultsRepair.Pace): two a second, the pace the webhook redelivery sweep's own requests keep.
// GitHub budgets the App, not a process, and asks a poller to send its requests one after another;
// a fixed pause rather than one spread over the pass's share leaves the runs a pass did not reach
// to the passes after it rather than reading faster.
const CIResultsRequestPace = 500 * time.Millisecond

const ciResultsRunsPerWindow = githubapp.MaxWorkflowRunsPage

var ciResultsPaths = [...]string{contracts.CIResultsPushPath, contracts.CIResultsPath}

var (
	errRunsEnded       = errors.New("the CI-results repair pass ended in a listing of CI-results runs")
	errRunsCapped      = errors.New("the CI-results repair pass read as many CI-results runs as one pass reads")
	errStateProbeEnded = errors.New("the read of a CI-results workflow's state outlasted its wait")
)

// CIResultsRepair reads each CI-results run whose workflow_run event Dispatch missed, so its
// results are recorded as the event's read would have recorded them (CIResults.Read). The delivery
// reconcile runs one pass of it in each of its own passes, under its lease, before it reads the
// delivery settings, so it runs whether or not delivery is configured (Reconcile.WithCIResults).
//
// For each repository a project defaults to, a pass lists the runs of the two CI-results workflows
// (contracts.CIResultsPath, contracts.CIResultsPushPath) created since the listing's watermark,
// which a process's first pass sets at CIResultsRetention ago and each listing moves on past the
// runs it finished, or once each CIResultsSweepInterval from CIResultsSweepReach ago: the 30 days
// GitHub lets a run be re-run, the 35 a re-run can then last and the 7 its report is kept. A later
// pass goes on with a sweep from where it stopped. A run GitHub has held queued for more than a day
// with no job (CIResultsQueueLimit, abandonedRun) counts as finished, so it holds neither the
// watermark nor a sweep. The pass reads each completed run whose latest attempt no read is
// recorded of with CIResults, at most CIResultsReadsPerPass of them. Ahead of any sweep, a
// process's first listing of each workflow lists the runs of its recent window (recentSince and
// recentUntil, readRecentRuns), and moves neither a watermark nor a sweep's position. A listing
// whose workflow's state no pass read in the last CIResultsMissingWorkflowWait reads it first, and
// lists nothing of a workflow other than active for that wait (readState). Once an hour a pass also
// names each repository a project defaults to that the App is missing from (checkApp).
//
// Its collaborators are fields its caller sets, so a test passes its own; NewCIResultsRepair sets
// a deployment's. Only the delivery reconcile's pass runs it, one pass at a time.
type CIResultsRepair struct {
	Pool      *store.Pool
	GitHub    *githubapp.Client
	Limits    *ratelimit.Store
	CIResults *CIResults
	Logger    *slog.Logger
	Pace      time.Duration

	now                      func() time.Time
	runsPerWindow            int
	passClock                clock.Clock
	appCheckedAt             time.Time
	ciRuns                   map[ciRunsKey]ciRunsListing
	queuedJobs               map[specresults.RunKey]jobsAnswer
	recentSince, recentUntil time.Time
	firstRepository          string
	missingUntil             map[ciRunsKey]time.Time
	states                   map[ciRunsKey]ciWorkflowState
	passes                   int
}

// NewCIResultsRepair is the repair a deployment runs: it reads GitHub with github, the App client
// whose calls obey the shared rate limits, reads those limits and records through pool, reads each
// run with a reader of CI-results runs on the same client and pool (NewCIResults), logs to
// slog.Default and leaves CIResultsRequestPace between two requests.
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
	recentResume          time.Time
	recent                bool
}

type ciWorkflowState struct {
	readAt time.Time
	tried  int
}

type ciResultsRepository struct {
	project, owner, name string
}

type ciResultsCounts struct {
	deadline      bool
	pagesCapped   bool
	probesUntil   time.Time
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
	r.passes++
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
		"ci_results_pages_capped", c.pagesCapped,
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
	repositories = r.inTurn(repositories)
	listings := [...]func(ctx context.Context, c *ciResultsCounts, project, owner, name, path string, until time.Time) (*ciResultsStop, string, bool){r.readRecentRuns, r.readRunsOf}
	for _, list := range listings {
		for i, repository := range repositories {
			for _, path := range ciResultsPaths {
				if c.runsRead >= CIResultsReadsPerPass {
					return nil, ""
				}
				if at, where, ended := list(ctx, c, repository.project, repository.owner, repository.name, path, until); ended {
					if c.pagesCapped {
						next := repositories[i]
						if i == 0 {
							next = repositories[1%len(repositories)]
						}
						r.firstRepository = next.owner + "/" + next.name
					}
					return at, where
				}
			}
		}
	}
	return nil, ""
}

func (r *CIResultsRepair) inTurn(repositories []ciResultsRepository) []ciResultsRepository {
	first := slices.IndexFunc(repositories, func(repository ciResultsRepository) bool {
		return repository.owner+"/"+repository.name == r.firstRepository
	})
	if first <= 0 {
		return repositories
	}
	return append(slices.Clone(repositories[first:]), repositories[:first]...)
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
	since := laterOf(r.recentSince, r.ciRuns[key].recentResume)
	capped := c.runsCapped
	finished, at, where, ended := r.listRuns(ctx, c, project, owner, name, key, since, r.recentUntil,
		"the listing of the recent "+path+" runs of "+repository, "dispatch: CI-results repair listed no recent CI-results runs of a workflow",
		func(windowUntil, _ time.Time) {
			if c.runsCapped > capped {
				return
			}
			state := r.ciRuns[key]
			state.recentResume = windowUntil
			remember(&r.ciRuns, key, state)
		})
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
	if r.clock().Before(r.missingUntil[key]) {
		return true, nil, "", false
	}
	if at, where, ended = r.readState(ctx, c, owner, name, key); ended {
		return false, at, where, true
	}
	if r.clock().Before(r.missingUntil[key]) {
		return true, nil, "", false
	}
	var open time.Time
	capped := c.runsCapped
	window := ciResultsRunsPerWindow
	if r.runsPerWindow > 0 {
		window = r.runsPerWindow
	}
	descending := false
	err := ListWorkflowRuns(ctx, r.deadlineClock(), r.GitHub, owner, name, key.path, since, until, window, window, func() error {
		if !descending && c.runPages >= CIResultsPagesPerPass {
			c.pagesCapped, ended = true, true
			return errRunsEnded
		}
		if r.cutShort(ctx, c) {
			ended = true
			return errRunsEnded
		}
		if limit := r.limited(ctx, githubapp.AppScope); limit != nil {
			at, where, ended = limit, listing, true
			return errRunsEnded
		}
		r.pace(ctx, c)
		descending = true
		c.runCalls++
		c.runPages++
		return nil
	}, func(windowUntil time.Time, runs []FetchedRun) error {
		descending = false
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
		remember(&r.missingUntil, key, r.clock().Add(CIResultsMissingWorkflowWait))
		return true, nil, "", false
	}
	githubreads.NoteFailure(ctx, err)
	r.Logger.Warn(warning, "repository", key.repository, "path", key.path, "error", err)
	return false, nil, "", false
}

func (r *CIResultsRepair) readState(ctx context.Context, c *ciResultsCounts, owner, name string, key ciRunsKey) (at *ciResultsStop, where string, ended bool) {
	now := r.clock()
	state := r.states[key]
	if state.tried == r.passes || !state.readAt.IsZero() && now.Sub(state.readAt) < CIResultsMissingWorkflowWait {
		return nil, "", false
	}
	read := "the read of the state of " + key.path + " of " + key.repository
	if r.cutShort(ctx, c) {
		return nil, "", true
	}
	if limit := r.limited(ctx, githubapp.AppScope); limit != nil {
		return limit, read, true
	}
	waits := r.deadlineClock()
	if c.probesUntil.IsZero() {
		c.probesUntil = waits.Now().Add(CIResultsStateProbeBudget)
	}
	if !waits.Now().Before(c.probesUntil) {
		return nil, "", false
	}
	state.tried = r.passes
	remember(&r.states, key, state)
	r.pace(ctx, c)
	c.runCalls++
	probe, done := waits.WithDeadlineCause(ctx, earlierOf(c.probesUntil, waits.Now().Add(CIResultsStateProbeTimeout)), errStateProbeEnded)
	workflow, err := r.workflowState(probe, owner, name, key.path)
	done()
	switch {
	case err == nil:
		state.readAt = now
		remember(&r.states, key, state)
		if workflow == "active" || workflow == "" {
			return nil, "", false
		}
		r.Logger.Info("dispatch: CI-results repair lists no runs of a CI-results workflow GitHub names not active",
			"repository", key.repository, "path", key.path, "state", workflow)
	case noRunsListed(err):
		state.readAt = now
		remember(&r.states, key, state)
	default:
		if limit := r.stopAt(err, githubapp.AppScope); limit != nil {
			return limit, read, true
		}
		if r.cutShort(ctx, c) {
			return nil, "", true
		}
		r.Logger.Warn("dispatch: CI-results repair did not read the state of a CI-results workflow; it lists the workflow and the next pass reads the state again",
			"repository", key.repository, "path", key.path, "error", err)
		return nil, "", false
	}
	remember(&r.missingUntil, key, now.Add(CIResultsMissingWorkflowWait))
	return nil, "", false
}

func (r *CIResultsRepair) workflowState(ctx context.Context, owner, name, path string) (string, error) {
	token, err := r.GitHub.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", fmt.Errorf("mint installation token for %s/%s: %w", owner, name, err)
	}
	target := githubapp.RepoPath(owner, name) + "/actions/workflows/" + url.PathEscape(path)
	body, status, header, err := readGitHubPage(ctx, r.deadlineClock(), r.GitHub, token, target)
	if err == nil {
		err = githubapp.CheckResponse(status, header, body)
	}
	if err != nil {
		return "", fmt.Errorf("read the state of %s of %s/%s: %w", path, owner, name, err)
	}
	var workflow struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(body, &workflow); err != nil {
		return "", fmt.Errorf("decode the state of %s of %s/%s: %w", path, owner, name, err)
	}
	return workflow.State, nil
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
