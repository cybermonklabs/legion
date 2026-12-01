package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// CIResultsRetention is how far back a pass lists the runs of the two CI-results workflows at most
// (readCIResultsRuns): the 7 days each job of ci-results.yaml keeps its report artifact, past which
// a read of the run finds no report to record.
const CIResultsRetention = 7 * 24 * time.Hour

// CIResultsReadsPerPass is the most CI-results runs one pass reads from GitHub (readRun): a read is
// several requests, so the first pass after a restart, which lists CIResultsRetention of runs no
// read may be recorded of, would spend the App's shared budget on them alone. A run whose read is
// recorded costs no request and is not counted. The runs the cap leaves are the next pass's: the
// watermark stops at the first of them (readRunsOf).
const CIResultsReadsPerPass = 100

// CIResultsSweepInterval is how often a listing starts at CIResultsRetention ago rather than at its
// watermark (readRunsOf): a re-run of a run keeps the run's creation time, so a later attempt of a
// run created before the watermark, whose workflow_run event was lost, is listed only by such a
// sweep. A process's first listing of each workflow of each repository is one.
const CIResultsSweepInterval = 24 * time.Hour

// ciResultsRunsPerWindow is the most runs one window of a listing holds before the listing halves
// it (delivery.ListWorkflowRuns's maxRuns): one page of the listing. A small window keeps the
// listing's newest window, from whose start the next pass lists where this one read every run
// (readRunsOf), a page or so, so a pass lists little more than the runs created since the pass
// before; the cost is a page for each window the first listing of a process halves.
const ciResultsRunsPerWindow = 10

// ciResultsPaths is the two workflow files a pass lists the runs of, in the order it lists them.
var ciResultsPaths = [...]string{contracts.CIResultsPushPath, contracts.CIResultsPath}

// errRunsEnded ends a listing's walk (delivery.ListWorkflowRuns) where the pass's bound or a rate
// limit ended the pass: before a page, or at a run the visit reached. errRunsCapped ends it after
// the window in which CIResultsReadsPerPass first left a run unread.
var (
	errRunsEnded  = errors.New("the CI reconcile pass ended in a listing of CI-results runs")
	errRunsCapped = errors.New("the CI reconcile pass read as many CI-results runs as one pass reads")
)

// ciRunsKey is one workflow's runs of one repository, whose listing a pass keeps the state of
// (Reconciler.ciRuns).
type ciRunsKey struct {
	repository, path string
}

// ciRunsListing is what a process keeps of the listings of one workflow's runs of one repository:
// from, the watermark, the creation time the next listing starts at (advance), and sweptAt, when a
// listing last started at CIResultsRetention ago instead (CIResultsSweepInterval), zero before the
// process's first.
type ciRunsListing struct {
	from, sweptAt time.Time
}

// readCIResultsRuns reads each CI-results run an event missed, once the pass has taken up its heads.
// For each repository a project defaults to (projectDefaults), under the name it has now, by the
// rename pairs the reader of CI-results runs was built with (delivery.CIResults.Renames), it lists
// the runs of each of the two CI-results workflows created at or after that listing's watermark,
// or from CIResultsRetention ago once each CIResultsSweepInterval, and never before (readRunsOf),
// and reads each completed run whose latest attempt no read is recorded of (specresults.ReadOf)
// with that reader (delivery.CIResults.Read), for the first project by key that defaults to the
// repository (specresults.DefaultRepositoryProjects), asked under the same pairs: the read refuses
// a run of a repository two projects default to, naming them. It reads at most
// CIResultsReadsPerPass runs, and lists nothing more once it has.
//
// Each page of a listing and each read is held as a head's read is: the pass's bound ends it where
// it stands (cutShort), a limit in force on the App before it, or one GitHub answers it with, ends
// the pass at the listing or the run it reached, and the pass leaves its pace before each (pace). A
// run it did not reach is the next pass's. A listing or a read that fails otherwise is named at WARN
// and noted on the pass's attempt (githubreads), and the pass goes on with the next. It answers the
// limit that ended the pass, with where.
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
	renames := r.CIResults.Renames()
	until := r.clock()
	floor := until.Add(-CIResultsRetention)
	for _, repository := range namesNow(renames, defaults) {
		projects, err := specresults.DefaultRepositoryProjects(ctx, r.Pool, renames, repository)
		if err != nil {
			if !r.cutShort(ctx, c) {
				r.Logger.Warn("ci reconcile read no projects to read the CI-results runs of a repository for", "repository", repository, "error", err)
			}
			return nil, ""
		}
		if len(projects) == 0 {
			continue
		}
		owner, name, err := refs.SplitGitHubRepo(repository)
		if err != nil {
			r.Logger.Warn("ci reconcile lists no CI-results runs of a repository whose name GitHub does not allow", "repository", repository, "error", err)
			continue
		}
		for _, path := range ciResultsPaths {
			if c.runsRead >= CIResultsReadsPerPass {
				return nil, ""
			}
			if at, where, ended := r.readRunsOf(ctx, c, projects[0], owner, name, path, floor, until); ended {
				return at, where
			}
		}
	}
	return nil, ""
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

// readRunsOf lists the runs of path of owner/name created from the listing's watermark, or from
// floor, CIResultsRetention before until, where the watermark is earlier, the process has none, or
// the listing's last sweep is CIResultsSweepInterval old, to until, and reads each completed one
// whose latest attempt no read is recorded of, for project (readCIResultsRuns). ended reports that
// the pass ends here: at its bound, or at the limit at, where.
//
// The listing walks its windows oldest first (delivery.ListWorkflowRuns), and reads each window's
// runs oldest first, so the runs a pass did not reach are all newer than those it read. After each
// window it finished it moves the watermark on (advance): to the creation time of the oldest run it
// has seen that it did not finish, one not completed, one whose read was pending or failed, or one
// CIResultsReadsPerPass left unread, so the next pass lists that run again; and where it finished
// every run it has seen, to the start of the window it just finished, so the next pass lists the
// newest window again and a run GitHub lists late in it is not missed. A window the pass's bound or
// a rate limit cut short moves nothing, so the next pass goes on from the last window this one
// finished; the window in which CIResultsReadsPerPass first left a run unread is the last it lists,
// so the watermark stops at that run, the oldest the cap left.
//
// A sweep, the listing from floor whatever the watermark, takes place once each
// CIResultsSweepInterval, from the moment it asks for its first page: a later attempt of a run
// created before the watermark keeps that run's creation time, so it is listed by a sweep alone,
// and its read is the latest attempt's. A sweep cut short goes on from the watermark, as every
// listing does, and lists no run older than it until the next sweep. The watermark and the sweep's
// time are held in memory alone: a process's first listing, a new holder of the lease's among
// them, is a sweep.
func (r *Reconciler) readRunsOf(ctx context.Context, c *counts, project, owner, name, path string, floor, until time.Time) (at *stop, where string, ended bool) {
	repository := owner + "/" + name
	listing := "the listing of the " + path + " runs of " + repository
	key := ciRunsKey{repository: repository, path: path}
	state := r.ciRuns[key]
	sweep := state.sweptAt.IsZero() || until.Sub(state.sweptAt) >= CIResultsSweepInterval
	since := laterOf(state.from, floor)
	if sweep {
		since = floor
	}
	// windowStart is the start of the window the listing visits next: since for the first, and for
	// each window after it the end of the window before, which is a second before the window's own
	// start (walkWindowed starts each window a second after the one before ends), so the watermark
	// never passes a run of the window.
	windowStart := since
	// open is the creation time of the oldest run the listing has seen and not finished, zero for
	// none. capped is how many runs the cap had left before this listing.
	var open time.Time
	capped := c.runsCapped
	err := delivery.ListWorkflowRuns(ctx, r.GitHub, owner, name, path, since, until, ciResultsRunsPerWindow, func() error {
		if r.cutShort(ctx, c) {
			ended = true
			return errRunsEnded
		}
		if limit := r.limited(ctx, githubapp.AppScope); limit != nil {
			at, where, ended = limit, listing, true
			return errRunsEnded
		}
		if sweep {
			sweep = false
			r.swept(key, until)
		}
		r.pace(ctx, c)
		c.runCalls++
		c.runPages++
		return nil
	}, func(windowUntil time.Time, runs []delivery.FetchedRun) error {
		slices.SortStableFunc(runs, func(a, b delivery.FetchedRun) int { return a.CreatedAt.Compare(b.CreatedAt) })
		for _, run := range runs {
			if run.Status != "completed" {
				open = earlierOf(open, run.CreatedAt)
				continue
			}
			c.runsListed++
			// GitHub names every run's attempt; one it named none of is its first.
			attempt := int64(1)
			if run.RunAttempt != nil {
				attempt = int64(*run.RunAttempt)
			}
			finished, limit, runWhere, stopped := r.readRun(ctx, c, project, specresults.RunKey{Repository: repository, RunID: run.RunID, Attempt: attempt})
			if stopped {
				at, where, ended = limit, runWhere, true
				return errRunsEnded
			}
			if !finished {
				open = earlierOf(open, run.CreatedAt)
			}
		}
		r.advance(key, since, open, windowStart)
		if c.runsCapped > capped {
			return errRunsCapped
		}
		windowStart = windowUntil
		return nil
	})
	if err == nil || errors.Is(err, errRunsEnded) || errors.Is(err, errRunsCapped) {
		return at, where, ended
	}
	if limit := stopAt(err, githubapp.AppScope); limit != nil {
		return limit, listing, true
	}
	if r.cutShort(ctx, c) {
		return nil, "", true
	}
	if noRunsListed(err) {
		return nil, "", false
	}
	githubreads.NoteFailure(ctx, err)
	r.Logger.Warn("ci reconcile listed no CI-results runs of a workflow", "repository", repository, "path", path, "error", err)
	return nil, "", false
}

// advance moves key's watermark on after a listing from since finished a window (readRunsOf): to
// open, the creation time of the oldest run the listing saw and did not finish, or to windowStart,
// the start of the window it finished, where it finished every run it saw. It never moves the
// watermark back, nor below since, which is never before the listing's floor.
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

// swept records that a listing of key's runs from CIResultsRetention ago began at now.
func (r *Reconciler) swept(key ciRunsKey, now time.Time) {
	state := r.ciRuns[key]
	state.sweptAt = now
	remember(&r.ciRuns, key, state)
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
// workflow to list, which is no failure of the pass: GitHub's 404, its answer for a workflow file
// the repository does not hold, as every repository a project defaults to but one whose CI runs the
// two workflows does not, and the App installed on no repository of its owner
// (githubapp.ErrNoInstallation), which checkApp names at WARN once an hour.
func noRunsListed(err error) bool {
	var status *githubapp.StatusError
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.As(err, &status) && status.Status == http.StatusNotFound
}

// readRun reads the latest attempt key names of one listed run for project, unless a read of it
// is recorded already (specresults.ReadOf), which costs no request, or the pass has read
// CIResultsReadsPerPass runs already, which leaves it to the next pass; and it counts what the read
// did. finished reports that the run needs no later read: its read is recorded, before or by this
// one. stopped reports that the pass ends at the run: at its bound, or at the limit at, where.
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
		if at := stopAt(err, githubapp.AppScope); at != nil {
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
