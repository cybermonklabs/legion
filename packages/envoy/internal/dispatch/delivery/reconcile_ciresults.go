package delivery

// reconcile_ciresults.go is the reconcile's repair of the CI-results runs no event brought
// (repairCIResultsRuns): a step of each pass, before the pass reads its delivery settings and under
// a bound of its own, which lists the runs of the two CI-results workflows of each repository a
// project defaults to and reads each completed run whose read is not recorded with the reader of
// CI-results runs (CIResults), as the intake reads the run a workflow_run event names. It needs no
// delivery setting, so it runs whether or not delivery is configured.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// CIResultsRecentReach is how far beyond one loop period before a process's first pass its
// recent listing reaches (Reconcile.recentSince). Listing that hour ahead of any older sweep
// windows reads runs created around a restart without waiting for the whole sweep. An hour
// exceeds both the loop period and the half hour allowed to a push run's jobs.
const CIResultsRecentReach = time.Hour

// CIResultsReadsPerPass is the most CI-results runs one pass reads from GitHub (readRun): a read is
// several requests, so the first pass after a restart, which sweeps CIResultsSweepReach of runs no
// read may be recorded of, would spend the App's shared budget on them alone. A run whose read is
// recorded costs no request and is not counted. The runs the cap leaves are the next pass's: the
// watermark, and a sweep's resume position, stop at the first of them (readRunsOf).
const CIResultsReadsPerPass = 100

// CIResultsShare is the part of the delivery reconcile's interval the repair takes at most in a
// pass, one part in CIResultsShare: its bound, ReconcileInterval/CIResultsShare, a minute of the
// five-minute interval (repairCIResultsRuns). The steps a backlog can make long run after the
// repair, so their backlog never keeps the runs from being read, and the bound keeps the repair
// from holding those steps back by more than that minute. What the repair leaves at its bound the
// next pass goes on with, from the watermark or the sweep's position (readRunsOf). At its pace
// (ciResultsPace) a minute holds at most about 120 of its calls of GitHub.
const CIResultsShare = 5

// CIResultsSweepInterval is how often a listing sweeps, starting at CIResultsSweepReach ago rather
// than at its watermark (readRunsOf): a re-run of a run keeps the run's creation time, so a later
// attempt of a run created before the watermark, whose workflow_run event was lost, is listed only
// by such a sweep, for as long as the attempt's report can be fresh. A process's first listing of
// each workflow of each repository is one, and the interval runs from the pass in which a sweep
// finished its range.
const CIResultsSweepInterval = 24 * time.Hour

// ciResultsRunsPerWindow is the most runs one window of a listing holds before the listing halves
// it (ListWorkflowRuns's maxRuns): one page of the listing. A small window keeps the listing's
// newest window, from whose start the next pass lists where this one read every run (readRunsOf),
// a page or so, so a pass lists little more than the runs created since the pass before; the cost
// is a page for each window the first listing of a process halves.
const ciResultsRunsPerWindow = 10

// ciResultsPace is the pause the repair leaves between two of its calls of GitHub (paceCIResults),
// on the pass's clock: two a second, as GitHub asks a poller to send its requests serially. The
// first pass of a process sweeps CIResultsSweepReach of runs and can read CIResultsReadsPerPass of
// them, each read several requests, so the pace spreads that work rather than spending the App's
// shared budget in one burst.
const ciResultsPace = 500 * time.Millisecond

// ciResultsPaths is the two workflow files the repair lists the runs of, in the order it lists them.
var ciResultsPaths = [...]string{contracts.CIResultsPushPath, contracts.CIResultsPath}

// errRunsEnded ends a listing's walk (ListWorkflowRuns) where the repair's context (the pass's,
// under the repair's bound) or a rate limit ended the repair: before a page, or at a run the visit
// reached. errRunsCapped ends it after the window in which CIResultsReadsPerPass first left a run
// unread.
var (
	errRunsEnded  = errors.New("the repair of CI-results runs ended in a listing of them")
	errRunsCapped = errors.New("the repair read as many CI-results runs as one pass reads")
)

// ciRunsKey is one workflow's runs of one repository, whose listing the reconcile keeps the state
// of (Reconcile.ciRuns).
type ciRunsKey struct {
	repository, path string
}

// ciRunsListing is what a process keeps of the listings of one workflow's runs of one repository:
// from, the watermark, the creation time the next listing starts at outside a sweep (advance);
// resume, the creation time an unfinished sweep goes on from (sweepTo), zero where none is
// unfinished; sweptAt, when a sweep last finished its range (CIResultsSweepInterval), zero
// before the process's first has; and recent, whether its recent listing finished (readRecentRuns).
type ciRunsListing struct {
	from, resume, sweptAt time.Time
	recent                bool
}

// ciResultsRepository is a default repository whose runs the repair lists, with the first project
// by key that defaults to it and its current GitHub owner and name.
type ciResultsRepository struct {
	project, owner, name string
}

// ciResultsCounts is what one pass's repair did, as its one INFO line reports it
// (repairCIResultsRuns). calls counts its calls of GitHub, each page of a listing and each read of
// a run, a read sending several requests one after another, and pages the pages alone. listed
// counts the completed runs the listings named, a run named by both recent listing and sweep
// counted twice, and read those whose latest attempt no read was recorded of (CIResults.Read).
// Of the runs read, recorded is those whose
// read recorded the run's results, refused those whose read refused the run and pending those
// GitHub had not completed; a run another reader recorded in between is none of these. failed
// counts the runs whose read failed, and those whose record of a read the repair could not ask
// for, and capped the runs no read was recorded of that it left unread once it had read
// CIResultsReadsPerPass: each waits for the next pass.
type ciResultsCounts struct {
	calls, pages, listed, read, recorded, refused, pending, failed, capped int
}

// repairCIResultsRuns reads the CI-results runs an event missed (readCIResultsRuns), with until as
// the end of every listing, under a bound of its own, and logs one INFO line of what it did: the
// pages it asked GitHub for, the runs it listed, read, recorded, refused, found pending, failed on
// and left to the cap, whether a rate limit ended it, with where, and whether its bound had passed
// when it ended. With no GitHub App there is no reader, and it does nothing.
//
// It runs once in each pass, after the head pass, the prune of applied deliveries and the close
// step, and before the pass reads its delivery settings (reconcileTimeline): its runs are each
// project's default repository's, which no delivery setting names, so it runs with or without
// delivery settings, and ahead of every step a backlog can make long. Its bound is
// ReconcileInterval/CIResultsShare on the pass's clock, or the end a test gives in its place
// (ciResultsDeadline): the repair's context is the pass's under that bound, which ends the repair
// alone, and is released as the repair returns, so the steps after it run under the pass's
// context as before. What it leaves at the bound the next pass goes on with, from the watermark or
// the sweep's position (readRunsOf).
//
// Its failures are its own: each is logged and noted on the pass's attempt (githubreads), and none
// reaches delivery_settings.last_error, so a repair that fails leaves a delivery pass that
// succeeded recorded as succeeded (RecordReconcileSuccess), as the runs backfills do.
func (r *Reconcile) repairCIResultsRuns(ctx context.Context, until time.Time) {
	if r.ciResults == nil {
		return
	}
	pass := ctx
	ctx, release := r.ciResultsDeadline.WithTimeout(r.clock, pass, ReconcileInterval/CIResultsShare)
	defer release()
	// The reader's page reads wait between their tries on the pass's clock, as every read the pass
	// makes does.
	r.ciResults.clock = r.clock
	var c ciResultsCounts
	limit, where := r.readCIResultsRuns(ctx, &c, until)
	attrs := []any{
		"pages", c.pages, "listed", c.listed, "read", c.read, "recorded", c.recorded, "refused", c.refused,
		"pending", c.pending, "failed", c.failed, "capped", c.capped, "rate_limited", limit != nil,
		"bound_reached", ctx.Err() != nil && pass.Err() == nil,
	}
	if limit != nil {
		attrs = append(attrs, "rate_limited_at", where)
	}
	slog.Info("dispatch delivery: repaired the CI-results runs no event brought", attrs...)
}

// readCIResultsRuns reads each CI-results run an event missed. For each repository a project
// defaults to (ciResultsDefaults), under the name it has now, by the rename pairs the reader of
// CI-results runs was built with (CIResults.Renames), it lists the runs of each of the two
// CI-results workflows created at or after that listing's watermark, never before
// CIResultsRetention ago, or, once each CIResultsSweepInterval, from CIResultsSweepReach ago, the
// longest a run can hold a fresh report after its creation, a sweep a later pass goes on with from
// where it stopped (readRunsOf), and reads each completed run whose latest attempt no read is
// recorded of (specresults.ReadOf) with that reader (CIResults.Read), for the first project by key
// that defaults to the repository (specresults.DefaultRepositoryProjects), asked under the same
// pairs: the read refuses a run of a repository two projects default to, naming them. It reads at
// most CIResultsReadsPerPass runs, and lists nothing more once it has.
//
// Before any watermark listing or sweep, every repository's workflows get their process-first
// recent listing (readRecentRuns). It moves neither watermark nor sweep position, and its reads
// count among this pass's CIResultsReadsPerPass. A listing left unfinished retries the same fixed
// window in the next pass.
//
// It leaves its pace before each page of a listing and each read but its first (paceCIResults).
// The end of its context, the pass's under the repair's bound (repairCIResultsRuns), ends it where
// it stands. A rate limit, one GitHub answers or one the shared ledger holds, which the client
// refuses the request with (githubapp's Limits), ends it at the listing or the run it reached, and
// it answers that limit, with where. A run it did not reach is the next pass's. A listing or a read
// that fails otherwise is named at WARN and noted on the pass's attempt (githubreads), and the
// repair goes on with the next.
func (r *Reconcile) readCIResultsRuns(ctx context.Context, c *ciResultsCounts, until time.Time) (*githubapp.RateLimitError, string) {
	defaults, err := ciResultsDefaults(ctx, r.pool)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch delivery: read no default repositories to list the CI-results runs of", "error", err)
			githubreads.NoteFailuref(ctx, "read the default repositories to list the CI-results runs of: %w", err)
		}
		return nil, ""
	}
	renames := r.ciResults.Renames()
	var repositories []ciResultsRepository
	for _, repository := range namesNow(renames, defaults) {
		projects, err := specresults.DefaultRepositoryProjects(ctx, r.pool, renames, repository)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch delivery: read no projects to read the CI-results runs of a repository for", "repository", repository, "error", err)
				githubreads.NoteFailuref(ctx, "read the projects to read the CI-results runs of %s for: %w", repository, err)
			}
			break
		}
		if len(projects) == 0 {
			continue
		}
		owner, name, err := refs.SplitGitHubRepo(repository)
		if err != nil {
			slog.Warn("dispatch delivery: lists no CI-results runs of a repository whose name GitHub does not allow", "repository", repository, "error", err)
			continue
		}
		repositories = append(repositories, ciResultsRepository{project: projects[0], owner: owner, name: name})
	}
	listings := [...]func(context.Context, *ciResultsCounts, string, string, string, string, time.Time) (*githubapp.RateLimitError, string, bool){r.readRecentRuns, r.readRunsOf}
	for _, list := range listings {
		for _, repository := range repositories {
			for _, path := range ciResultsPaths {
				if c.read >= CIResultsReadsPerPass {
					return nil, ""
				}
				if limit, where, ended := list(ctx, c, repository.project, repository.owner, repository.name, path, until); ended {
					return limit, where
				}
			}
		}
	}
	return nil, ""
}

// ciResultsDefaults is every repository a project defaults to, lower-cased, each once.
func ciResultsDefaults(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct lower(default_repo) from projects where default_repo is not null`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// namesNow is each of defaults, the repositories projects default to as their rows store them,
// under the name its repository has now (renames), lowercased, each once, in order: a row a build
// before the rename pass stored under an old name lists the repository's runs under its new one,
// once.
func namesNow(renames refs.Renames, defaults []string) []string {
	names := make([]string, 0, len(defaults))
	for _, repository := range defaults {
		names = append(names, strings.ToLower(renames.Canonical(repository)))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// readRecentRuns lists this process's fixed recent window before its watermark listings and
// sweeps. Each workflow of each repository gets one finished listing in the process's life; a
// listing that failed or ended early retries the same window at the next pass. Neither the
// watermark nor the sweep position moves, and each read counts toward CIResultsReadsPerPass.
func (r *Reconcile) readRecentRuns(ctx context.Context, c *ciResultsCounts, project, owner, name, path string, until time.Time) (limit *githubapp.RateLimitError, where string, ended bool) {
	repository := owner + "/" + name
	key := ciRunsKey{repository: repository, path: path}
	if r.ciRuns[key].recent {
		return nil, "", false
	}
	if r.recentUntil.IsZero() {
		r.recentUntil = until
	}
	finished, limit, where, ended := r.listRuns(ctx, c, project, owner, name, key, r.recentSince, r.recentUntil,
		"the listing of the recent "+path+" runs of "+repository, "dispatch delivery: listed no recent CI-results runs of a workflow", nil)
	if finished {
		state := r.ciRuns[key]
		state.recent = true
		r.rememberCIRuns(key, state)
	}
	return limit, where, ended
}

// readRunsOf lists the runs of path of owner/name created from the listing's watermark, or from
// CIResultsRetention before until where the watermark is earlier or the process has none, to
// until, and reads each completed one whose latest attempt no read is recorded of, for project
// (readCIResultsRuns); a sweep starts the listing earlier (below). ended reports that the repair
// ends here: at the end of the repair's context, or at a rate limit, which it answers as limit,
// with where it ended.
//
// The listing walks its windows oldest first (ListWorkflowRuns), and reads each window's runs
// oldest first, so the runs a pass did not reach are all newer than those it read. After each
// window it finished it moves the watermark on (advance): to the creation time of the oldest run it
// has seen that it did not finish, one not completed, one whose read was pending or failed, or one
// CIResultsReadsPerPass left unread, so the next pass lists that run again; and where it finished
// every run it has seen, to the start of the window it just finished, so the next pass lists the
// newest window again and a run GitHub lists late in it is not missed. A window the end of the
// repair's context or a rate limit cut short moves nothing, so the next pass goes on from the last
// window this one finished; the window in which CIResultsReadsPerPass first left a run unread is
// the last it lists, so the watermark stops at that run, the oldest the cap left.
//
// A sweep lists from earlier, once each CIResultsSweepInterval: from CIResultsSweepReach before
// until, since a later attempt of a run created before the watermark keeps that run's creation
// time, so it is listed by a sweep alone, and its read is the latest attempt's; a re-run started
// on the last day GitHub lets the run be re-run, CIResultsRerunLimit after its creation, can
// complete and upload a fresh report up to CIResultsRunTimeLimit after it starts, and the report
// is kept CIResultsRetention from then. After each window it finished the sweep moves its own
// resume position on (sweepTo), to the oldest run it saw and did not finish, as the watermark
// moves, or to the end of that window where it finished every run it saw, never back and never
// before CIResultsSweepReach ago, so a sweep that saw such an attempt running lists it again until
// it completes. The sweep is done only once that position reaches where the listing from the
// watermark started, the runs from there on being the watermark's; the interval to the next sweep
// runs from then. Until then each pass's listing starts at the position, so a sweep the end of the
// repair's context, a rate limit or the cap cut short, or one that left a run pending or unread
// after a failed read, goes on from where it stopped before the runs from the watermark. The
// watermark, the position and the sweep's time are held in memory alone: a process's first
// listing, a new holder of the reconcile's lease's among them, is a sweep, and lists every run of
// CIResultsSweepReach again.
func (r *Reconcile) readRunsOf(ctx context.Context, c *ciResultsCounts, project, owner, name, path string, until time.Time) (limit *githubapp.RateLimitError, where string, ended bool) {
	repository := owner + "/" + name
	key := ciRunsKey{repository: repository, path: path}
	state := r.ciRuns[key]
	// ordinary is where the listing starts outside a sweep, and where a sweep's range ends: the
	// watermark, never before CIResultsRetention ago. A sweep starts before it, at its resume
	// position or, for a new one, at CIResultsSweepReach ago, and never before that.
	ordinary := laterOf(state.from, until.Add(-CIResultsRetention))
	sweep := !state.resume.IsZero() || state.sweptAt.IsZero() || until.Sub(state.sweptAt) >= CIResultsSweepInterval
	since := ordinary
	if sweep {
		since = laterOf(state.resume, until.Add(-CIResultsSweepReach))
	}
	// windowStart is the start of the window the listing visits next: since for the first, and for
	// each window after it the end of the window before, which is a second before the window's own
	// start (walkWindowed starts each window a second after the one before ends), so the watermark
	// never passes a run of the window.
	windowStart := since
	_, limit, where, ended = r.listRuns(ctx, c, project, owner, name, key, since, until,
		"the listing of the "+path+" runs of "+repository, "dispatch delivery: listed no CI-results runs of a workflow",
		func(windowUntil, open time.Time) {
			r.advance(key, since, open, windowStart)
			if sweep {
				sweep = !r.sweepTo(key, ordinary, open, windowUntil, until)
			}
			windowStart = windowUntil
		})
	return limit, where, ended
}

// listRuns walks the windows of key's runs oldest first, reading each completed run with no
// recorded read. afterWindow, when non-nil, advances the watermark and sweep after a whole
// window. open is the oldest run still unfinished. A context end, rate limit or read cap cuts the
// listing short; a failed listing retries later. A missing workflow counts as finished.
func (r *Reconcile) listRuns(ctx context.Context, c *ciResultsCounts, project, owner, name string, key ciRunsKey, since, until time.Time, listing, warning string, afterWindow func(windowUntil, open time.Time)) (finished bool, limit *githubapp.RateLimitError, where string, ended bool) {
	var open time.Time
	capped := c.capped
	err := ListWorkflowRuns(ctx, r.clock, r.github, owner, name, key.path, since, until, ciResultsRunsPerWindow, func() error {
		if ctx.Err() != nil {
			ended = true
			return errRunsEnded
		}
		r.paceCIResults(ctx, c)
		c.calls++
		c.pages++
		return nil
	}, func(windowUntil time.Time, runs []FetchedRun) error {
		slices.SortStableFunc(runs, func(a, b FetchedRun) int { return a.CreatedAt.Compare(b.CreatedAt) })
		for _, run := range runs {
			if run.Status != "completed" {
				open = earlierOf(open, run.CreatedAt)
				continue
			}
			c.listed++
			// GitHub names every run's attempt; one it named none of is its first.
			attempt := int64(1)
			if run.RunAttempt != nil {
				attempt = int64(*run.RunAttempt)
			}
			done, runLimit, runWhere, stopped := r.readRun(ctx, c, project, specresults.RunKey{Repository: key.repository, RunID: run.RunID, Attempt: attempt})
			if stopped {
				limit, where, ended = runLimit, runWhere, true
				return errRunsEnded
			}
			if !done {
				open = earlierOf(open, run.CreatedAt)
			}
		}
		if afterWindow != nil {
			afterWindow(windowUntil, open)
		}
		if c.capped > capped {
			return errRunsCapped
		}
		return nil
	})
	if err == nil || errors.Is(err, errRunsEnded) || errors.Is(err, errRunsCapped) {
		return err == nil, limit, where, ended
	}
	if limited, ok := githubapp.AsRateLimit(err); ok {
		return false, limited, listing, true
	}
	if ctx.Err() != nil {
		return false, nil, "", true
	}
	if noRunsListed(err) {
		return true, nil, "", false
	}
	githubreads.NoteFailure(ctx, err)
	slog.Warn(warning, "repository", key.repository, "path", key.path, "error", err)
	return false, nil, "", false
}

// paceCIResults leaves ciResultsPace on the pass's clock before each call of GitHub the repair
// makes but its first (ciResultsCounts.calls), so a repair of one call takes no longer than that
// call. The end of the repair's context ends the pause, and the call after it then fails on that
// context.
func (r *Reconcile) paceCIResults(ctx context.Context, c *ciResultsCounts) {
	if c.calls == 0 {
		return
	}
	_ = r.clock.Sleep(ctx, ciResultsPace)
}

// advance moves key's watermark on after a listing from since finished a window (readRunsOf): to
// open, the creation time of the oldest run the listing saw and did not finish, or to windowStart,
// the start of the window it finished, where it finished every run it saw. It never moves the
// watermark back, nor below since, where the listing started.
func (r *Reconcile) advance(key ciRunsKey, since, open, windowStart time.Time) {
	from := windowStart
	if !open.IsZero() {
		from = open
	}
	from = laterOf(from, since)
	if state := r.ciRuns[key]; from.After(state.from) {
		state.from = from
		r.rememberCIRuns(key, state)
	}
}

// sweepTo moves key's sweep on after its listing finished a window that ends at windowUntil
// (readRunsOf): its resume position goes to open, the creation time of the oldest run the listing
// saw and did not finish, or, where it finished every run it saw, to windowUntil. Neither is
// before the listing's start, the position it resumed from or CIResultsSweepReach before now,
// whichever is later, so the position never moves back and never before the sweep's reach. Once
// the position reaches ordinary, where the listing from the watermark started, the sweep has
// finished its range: it holds no position and is recorded as swept at now, and sweepTo answers
// that it has.
func (r *Reconcile) sweepTo(key ciRunsKey, ordinary, open, windowUntil, now time.Time) (finished bool) {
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
	r.rememberCIRuns(key, state)
	return finished
}

// rememberCIRuns keeps state as key's listing for the passes after this one, making the map on the
// first listing there is.
func (r *Reconcile) rememberCIRuns(key ciRunsKey, state ciRunsListing) {
	if r.ciRuns == nil {
		r.ciRuns = make(map[ciRunsKey]ciRunsListing, 1)
	}
	r.ciRuns[key] = state
}

// laterOf is the later of a and b.
func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// earlierOf is the earlier of a and b, where a zero a is none.
func earlierOf(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

// noRunsListed reports whether err, a listing's failure, says the repository has no run of the
// workflow to list, which is no failure of the repair: GitHub's 404, its answer for a workflow file
// the repository does not hold, as every repository a project defaults to but one whose CI runs the
// two workflows does not, and the App installed on no repository of its owner
// (githubapp.ErrNoInstallation).
func noRunsListed(err error) bool {
	var status *githubapp.StatusError
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.As(err, &status) && status.Status == http.StatusNotFound
}

// readRun reads the latest attempt key names of one listed run for project, unless a read of it
// is recorded already (specresults.ReadOf), which costs no request, or the repair has read
// CIResultsReadsPerPass runs already, which leaves it to the next pass; and it counts what the read
// did. finished reports that the run needs no later read: its read is recorded, before or by this
// one. stopped reports that the repair ends at the run: at the end of the repair's context, or at
// a rate limit, which it answers as limit, with where it ended.
func (r *Reconcile) readRun(ctx context.Context, c *ciResultsCounts, project string, key specresults.RunKey) (finished bool, limit *githubapp.RateLimitError, where string, stopped bool) {
	_, found, err := specresults.ReadOf(ctx, r.pool, key)
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return false, nil, "", true
		}
		c.failed++
		slog.Warn("dispatch delivery: did not read whether a CI-results run's read is recorded",
			"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "error", err)
		githubreads.NoteFailuref(ctx, "read whether the read of run %d attempt %d of %s is recorded: %w", key.RunID, key.Attempt, key.Repository, err)
		return false, nil, "", false
	case found:
		return true, nil, "", false
	case c.read >= CIResultsReadsPerPass:
		c.capped++
		return false, nil, "", false
	}
	if ctx.Err() != nil {
		return false, nil, "", true
	}
	r.paceCIResults(ctx, c)
	c.calls++
	read, err := r.ciResults.Read(ctx, project, key)
	if err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			return false, limited, fmt.Sprintf("run %d attempt %d of %s", key.RunID, key.Attempt, key.Repository), true
		}
		if ctx.Err() != nil {
			return false, nil, "", true
		}
		c.read++
		c.failed++
		githubreads.NoteFailure(ctx, err)
		slog.Warn("dispatch delivery: did not read a CI-results run; the next pass reads it again",
			"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "project", project, "error", err)
		return false, nil, "", false
	}
	c.read++
	switch read.Outcome {
	case specresults.ReadRecorded:
		c.recorded++
	case specresults.ReadRefused:
		c.refused++
	case CIRunPending:
		c.pending++
		return false, nil, "", false
	}
	return true, nil, "", false
}
