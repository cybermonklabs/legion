package delivery

// reconcile_ciresults.go is the reconcile's repair of the CI-results runs a failed read left owed
// (repairCIResultsRuns): a step of each pass, before the pass reads its delivery settings and under
// a bound of its own, which reads with the reader of CI-results runs (CIResults) each run the GitHub
// intake owed after its read of the run failed or was pending, and lists once the window each
// envelope that named no run owed (ci_results_owed.go). The intake reads the run each workflow_run
// event names, and Dispatch's webhook redelivery brings an event that never arrived, so a pass
// that owes nothing asks GitHub nothing. It needs no delivery setting, so it runs whether or not
// delivery is configured.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// ciResultsRepairCaller is the caller kind the rate reading counts the repair's calls to GitHub
// under, apart from the calls of the rest of its pass (githubreads.DeliveryReconcile).
const ciResultsRepairCaller = "ci_results_repair"

// CIResultsRetention is the 7 days each job of ci-results.yaml keeps its report artifact after it
// uploads it (CIResultsReportReach).
const CIResultsRetention = 7 * 24 * time.Hour

// CIResultsRerunLimit is how long after a run's creation GitHub lets it be re-run: "You can re-run
// a workflow run, all failed jobs in a workflow run, or specific jobs in a workflow run up to 30
// days after its initial run" (GitHub's Re-running workflows and jobs). A re-run uploads a fresh
// report, kept CIResultsRetention from that upload (CIResultsReportReach).
const CIResultsRerunLimit = 30 * 24 * time.Hour

// CIResultsRunTimeLimit is the longest one attempt of a run can last: GitHub's Actions limits give
// a workflow run's run time as "35 days / workflow run. If a workflow run reaches this limit, the
// workflow run is cancelled. This period includes execution duration, and time spent on waiting
// and approval." They do not say whether a re-run attempt starts that period again, so
// CIResultsReportReach takes the worst case: an attempt ends, and its jobs upload their reports,
// up to this long after it starts, a re-run started on the last day of its run's
// CIResultsRerunLimit among them.
const CIResultsRunTimeLimit = 35 * 24 * time.Hour

// CIResultsReportReach is the longest a run can hold a fresh report after its creation: a re-run
// starts up to CIResultsRerunLimit after the run's creation and ends up to CIResultsRunTimeLimit
// after it starts, and each of its jobs' reports is kept CIResultsRetention after its upload, so 72
// days. A run is created before its read is owed, and a listing's runs before its window ends, so
// a row owed longer ago than this can find no report to record (dropExpired).
const CIResultsReportReach = CIResultsRerunLimit + CIResultsRunTimeLimit + CIResultsRetention

// CIResultsReadsPerPass is the most CI-results runs one pass reads from GitHub (readRun): a read is
// several requests, so a pass after an outage that left many reads owed would otherwise spend the
// App's shared budget on them alone. A run whose read is recorded costs no request and is not
// counted. The rows the cap leaves are the next pass's.
const CIResultsReadsPerPass = 100

// CIResultsShare is the part of the delivery reconcile's interval the repair takes at most in a
// pass, one part in CIResultsShare: its bound, ReconcileInterval/CIResultsShare, a minute of the
// five-minute interval (repairCIResultsRuns). The steps a backlog can make long run after the
// repair, so their backlog never keeps an owed run from being read, and the bound keeps the repair
// from holding those steps back by more than that minute. A row whose read or listing the bound
// cuts is owed again after the backoff of a failed one, so the next pass begins at the row after
// it, and the rows the repair did not reach stay owed as they were. At its pace (ciResultsPace) a
// minute holds at most about 120 of its calls of GitHub.
const CIResultsShare = 5

// ciResultsPace is the pause the repair leaves between two of its calls of GitHub (paceCIResults),
// on the pass's clock: two a second, as GitHub asks a poller to send its requests serially. A pass
// after an outage can owe CIResultsReadsPerPass reads, each several requests, so the pace spreads
// that work rather than spending the App's shared budget in one burst.
const ciResultsPace = 500 * time.Millisecond

// errRunsEnded ends an owed listing's walk (ListWorkflowRuns) where the repair's context or a rate
// limit ended the repair. errRunsCapped ends it after the window in which CIResultsReadsPerPass
// first left a run unread.
var (
	errRunsEnded  = errors.New("the repair of CI-results runs ended in a listing of them")
	errRunsCapped = errors.New("the repair read as many CI-results runs as one pass reads")
)

// ciResultsCounts is what one pass's repair did, as its one INFO line reports it
// (repairCIResultsRuns). calls counts its calls of GitHub, each page of a listing and each read of
// a run, a read sending several requests one after another, and pages the pages alone. listed
// counts the completed runs the owed listings named, and read the runs it read because no read of
// their attempt was recorded. Of those, recorded counts the runs whose read recorded their results,
// refused those whose read refused them, pending those GitHub had not completed, and superseded the
// owed runs GitHub names a later attempt of; a run another reader recorded in between is none of
// these. failed counts the runs whose read failed and those whose record of a read or projects the
// repair could not ask Postgres for, capped the runs it left unread once it had read
// CIResultsReadsPerPass, unowned the rows of a repository no project defaults to any more, which it
// deletes unread, cut the row whose read or listing the repair's bound cut short, owed again after
// its backoff, and expired the rows it dropped past CIResultsReportReach.
type ciResultsCounts struct {
	calls, pages, listed, read, recorded, refused, pending, superseded, failed, capped, unowned, cut, expired int
}

// runRead is what readRun made of one run.
type runRead int

const (
	// runDone: a read of the run is recorded, before or by this one.
	runDone runRead = iota
	// runAgain: the read was pending or failed; a later one reads the run.
	runAgain
	// runSuperseded: GitHub names a later attempt of the run its latest, which the read of this
	// attempt never reads (ErrAttemptNotLatest).
	runSuperseded
	// runLeft: the repair read nothing of the run: the cap, or Postgres not answering whether its
	// read is recorded.
	runLeft
	// runStopped: the repair ends at the run: a rate limit, or its context ended before the read
	// began.
	runStopped
	// runCut: the end of the repair's context cut the read short. The repair ends there, and the
	// row that owes the read is owed again as a failed read's is.
	runCut
)

// repairCIResultsRuns reads the CI-results runs failed reads left owed (readOwedCIResults), as of
// now, under a bound of its own, and logs one INFO line of what it did: how many rows were owed as
// it began and how many remain as it ends, what it dropped as expired, the pages it asked GitHub
// for, the runs it listed, read, recorded, refused, found pending, found superseded, failed on and
// left to the cap, the rows of a repository no project defaults to, the row whose read or listing
// its end cut short, whether a rate limit ended it, with where, and whether its bound had passed
// when it ended. With no GitHub App there is no reader, and it does nothing.
//
// It runs once in each pass, after the head pass, the prune of applied deliveries and the close
// step, and before the pass reads its delivery settings (runOnce): an owed run is a project's
// default repository's, which no delivery setting names, so it runs with or without delivery
// settings, and ahead of every step a backlog can make long. Its bound is
// ReconcileInterval/CIResultsShare on the pass's clock, or the end a test gives in its place
// (ciResultsDeadline): the repair's context is the pass's under that bound, which ends the repair
// alone, and is released as the repair returns, so the steps after it run under the pass's
// context as before. Its counts of the owed rows are made on the pass's context, so a repair its
// bound ended still reports what remains.
//
// Its failures are its own: each is logged and noted on the pass's attempt (githubreads), and none
// reaches delivery_settings.last_error, so a repair that fails leaves a delivery pass that
// succeeded recorded as succeeded (RecordReconcileSuccess), as the runs backfills do.
func (r *Reconcile) repairCIResultsRuns(ctx context.Context, now time.Time) {
	if r.ciResults == nil {
		return
	}
	pass := ctx
	ctx, release := r.ciResultsDeadline.WithTimeout(r.clock, githubrate.WithCaller(pass, ciResultsRepairCaller), ReconcileInterval/CIResultsShare)
	defer release()
	// The reader's page reads wait between their tries on the pass's clock, as every read the pass
	// makes does.
	r.ciResults.clock = r.clock
	var c ciResultsCounts
	owed := countOwedCIResults(pass, r.pool)
	limit, where := r.readOwedCIResults(ctx, &c, now)
	attrs := []any{
		"owed", owed, "remain", countOwedCIResults(pass, r.pool), "expired", c.expired, "pages", c.pages, "listed", c.listed,
		"read", c.read, "recorded", c.recorded, "refused", c.refused, "pending", c.pending, "superseded", c.superseded,
		"failed", c.failed, "capped", c.capped, "unowned", c.unowned, "cut", c.cut, "rate_limited", limit != nil,
		"bound_reached", ctx.Err() != nil && pass.Err() == nil,
	}
	if limit != nil {
		attrs = append(attrs, "rate_limited_at", where)
	}
	slog.Info("dispatch delivery: read the CI-results runs failed reads left owed", attrs...)
}

// readOwedCIResults drops the owed rows past CIResultsReportReach (dropExpired), then reads each
// owed run due at now (readOwedRuns), and then lists each owed window due at now
// (readOwedListings). Each run is read for the first project by key that defaults to its
// repository (specresults.DefaultRepositoryProjects): the read refuses a run of a repository two
// projects default to, naming them.
//
// The end of its context, the pass's under the repair's bound (repairCIResultsRuns), ends it where
// it stands: a read or a listing it cuts short is owed again after the backoff of a failed one, so
// the next pass begins at the row after it. A rate limit, one GitHub answers or one the shared
// ledger holds, which the client refuses the request with (githubapp's Limits), ends it at the
// listing or the run it reached, and it answers that limit, with where; that row stays owed as it
// was, since the limit holds every row alike. Each row it did not reach stays owed as it was.
func (r *Reconcile) readOwedCIResults(ctx context.Context, c *ciResultsCounts, now time.Time) (*githubapp.RateLimitError, string) {
	r.dropExpired(ctx, c, now)
	projects := map[string]string{}
	if limit, where, ended := r.readOwedRuns(ctx, c, projects, now); ended {
		return limit, where
	}
	limit, where, _ := r.readOwedListings(ctx, c, projects, now)
	return limit, where
}

// dropExpired deletes each owed row whose read can find no fresh report any more: a run owed
// before CIResultsReportReach ago, or a listing whose window ended before then. Each is named at
// WARN, since its results are never recorded.
func (r *Reconcile) dropExpired(ctx context.Context, c *ciResultsCounts, now time.Time) {
	runs, listings, err := dropOwedCIResultsBefore(ctx, r.pool, now.Add(-CIResultsReportReach))
	for _, run := range runs {
		slog.Warn("dispatch delivery: dropped an owed read of a CI-results run no report of which can still be fresh",
			"repository", run.key.Repository, "run_id", run.key.RunID, "attempt", run.key.Attempt, "owed_at", run.owedAt, "reads", run.reads)
	}
	for _, listing := range listings {
		slog.Warn("dispatch delivery: dropped an owed listing of CI-results runs no report of which can still be fresh",
			"repository", listing.repository, "path", listing.path, "created_since", listing.since, "created_until", listing.until, "reads", listing.reads)
	}
	c.expired += len(runs) + len(listings)
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch delivery: dropped no expired owed reads of CI-results runs", "error", err)
		githubreads.NoteFailuref(ctx, "drop the expired owed reads of CI-results runs: %w", err)
	}
}

// projectOf is the first project by key that defaults to repository, "" where none does, from
// projects, which keeps each repository's answer for the rest of the repair.
func (r *Reconcile) projectOf(ctx context.Context, projects map[string]string, repository string) (string, error) {
	if project, read := projects[repository]; read {
		return project, nil
	}
	found, err := specresults.DefaultRepositoryProjects(ctx, r.pool, repository)
	if err != nil {
		return "", err
	}
	project := ""
	if len(found) > 0 {
		project = found[0]
	}
	projects[repository] = project
	return project, nil
}

// readOwedRuns reads each owed run due at now, at most CIResultsReadsPerPass of them, the longest
// due first, for its repository's project (projectOf). A read recorded or refused, before or by
// this one, deletes the run's row, as does a later attempt GitHub names its latest, and a
// repository no project defaults to any more. A read that is pending or fails keeps the row for a
// read ciResultsOwedBackoff later, and so does a read the end of the repair's context cut short,
// so the next pass begins at the row after it. ended reports that the repair ends here (readRun's
// runStopped and runCut).
func (r *Reconcile) readOwedRuns(ctx context.Context, c *ciResultsCounts, projects map[string]string, now time.Time) (limit *githubapp.RateLimitError, where string, ended bool) {
	owed, err := owedCIResultsRuns(ctx, r.pool, now, CIResultsReadsPerPass)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", true
		}
		slog.Warn("dispatch delivery: read no owed reads of CI-results runs", "error", err)
		githubreads.NoteFailuref(ctx, "read the owed reads of CI-results runs: %w", err)
		return nil, "", false
	}
	for _, run := range owed {
		project, err := r.projectOf(ctx, projects, run.key.Repository)
		if err != nil {
			if ctx.Err() != nil {
				return nil, "", true
			}
			c.failed++
			slog.Warn("dispatch delivery: read no projects to read an owed CI-results run for", "repository", run.key.Repository, "error", err)
			githubreads.NoteFailuref(ctx, "read the projects to read an owed CI-results run of %s for: %w", run.key.Repository, err)
			continue
		}
		outcome := runDone
		if project == "" {
			c.unowned++
		} else {
			outcome, limit, where = r.readRun(ctx, c, project, run.key)
		}
		switch outcome {
		case runStopped:
			return limit, where, true
		case runLeft:
			continue
		case runSuperseded:
			c.superseded++
		case runCut:
			c.cut++
		}
		if err := settleOwedCIResultsRun(ctx, r.pool, run, outcome == runAgain || outcome == runCut, now); err != nil {
			slog.Warn("dispatch delivery: did not settle an owed read of a CI-results run",
				"repository", run.key.Repository, "run_id", run.key.RunID, "attempt", run.key.Attempt, "error", err)
			githubreads.NoteFailuref(ctx, "settle the owed read of run %d attempt %d of %s: %w", run.key.RunID, run.key.Attempt, run.key.Repository, err)
		}
		if outcome == runCut {
			return nil, "", true
		}
	}
	return nil, "", false
}

// readOwedListings lists each owed window due at now, the longest due first, for its repository's
// project (projectOf), until the repair has read CIResultsReadsPerPass runs (listOwed). A listing
// that finished, every run it named done, deletes its row, as does a repository no project
// defaults to any more; one that failed, or named a run not completed, pending or failed, keeps the
// row for a listing ciResultsOwedBackoff later, and so does one the end of the repair's context cut
// short, so the next pass begins at the listing after it; one the cap or a rate limit cut short
// keeps its due time. Each row kept records how far its listing got (listOwed's through), where its
// next listing starts. ended reports that the repair ends here.
func (r *Reconcile) readOwedListings(ctx context.Context, c *ciResultsCounts, projects map[string]string, now time.Time) (limit *githubapp.RateLimitError, where string, ended bool) {
	owed, err := owedCIResultsListings(ctx, r.pool, now)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", true
		}
		slog.Warn("dispatch delivery: read no owed listings of CI-results runs", "error", err)
		githubreads.NoteFailuref(ctx, "read the owed listings of CI-results runs: %w", err)
		return nil, "", false
	}
	for _, listing := range owed {
		if c.read >= CIResultsReadsPerPass {
			return nil, "", false
		}
		project, err := r.projectOf(ctx, projects, listing.repository)
		if err != nil {
			if ctx.Err() != nil {
				return nil, "", true
			}
			c.failed++
			slog.Warn("dispatch delivery: read no projects to list owed CI-results runs for", "repository", listing.repository, "error", err)
			githubreads.NoteFailuref(ctx, "read the projects to list owed CI-results runs of %s for: %w", listing.repository, err)
			continue
		}
		outcome, through := runDone, time.Time{}
		if project == "" {
			c.unowned++
		} else {
			outcome, through, limit, where = r.listOwed(ctx, c, project, listing)
		}
		if outcome == runCut {
			c.cut++
		}
		if err := settleOwedCIResultsListing(ctx, r.pool, listing, outcome == runDone, outcome == runAgain || outcome == runCut, through, now); err != nil {
			slog.Warn("dispatch delivery: did not settle an owed listing of CI-results runs",
				"repository", listing.repository, "path", listing.path, "created_until", listing.until, "error", err)
			githubreads.NoteFailuref(ctx, "settle the owed listing of %s runs of %s: %w", listing.path, listing.repository, err)
		}
		switch outcome {
		case runStopped, runCut:
			return limit, where, true
		case runLeft:
			return nil, "", false
		}
	}
	return nil, "", false
}

// listOwed lists the runs of listing's workflow created from where its last listing stopped
// (listing.from) to the end of its window, oldest window first (ListWorkflowRuns), and reads each
// completed one for project, its latest attempt (readRun). It answers runDone where every run it
// named is done, or GitHub holds no such workflow (noRunsListed); runAgain where a run is not
// completed or its read is not done, or the listing failed; runLeft where the cap left a run
// unread; runCut where the end of the repair's context ended it once it had called GitHub; and
// runStopped, with the limit and where it ended, at a rate limit, or at that end before its first
// call. through is the end of the longest prefix of the windows it visited in which every run was
// done, zero where it finished none: a window that holds a run not done ends the prefix, so the
// next listing lists that run again.
func (r *Reconcile) listOwed(ctx context.Context, c *ciResultsCounts, project string, listing owedCIResultsListing) (outcome runRead, through time.Time, limit *githubapp.RateLimitError, where string) {
	owner, name, err := refs.SplitGitHubRepo(listing.repository)
	if err != nil {
		slog.Warn("dispatch delivery: lists no owed CI-results runs of a repository whose name GitHub does not allow", "repository", listing.repository, "error", err)
		return runDone, through, nil, ""
	}
	open, prefix := false, true
	capped, calls := c.capped, c.calls
	ended := func() runRead {
		if c.calls > calls {
			return runCut
		}
		return runStopped
	}
	err = ListWorkflowRuns(ctx, r.clock, r.github, owner, name, listing.path, listing.from, listing.until, workflowRunsPageSize, func() error {
		r.paceCIResults(ctx, c)
		if ctx.Err() != nil {
			return errRunsEnded
		}
		c.calls++
		c.pages++
		return nil
	}, func(windowUntil time.Time, runs []FetchedRun) error {
		windowOpen := false
		for _, run := range runs {
			if run.Status != "completed" {
				windowOpen = true
				continue
			}
			c.listed++
			// GitHub names every run's attempt; one it named none of is its first.
			attempt := int64(1)
			if run.RunAttempt != nil {
				attempt = int64(*run.RunAttempt)
			}
			read, runLimit, runWhere := r.readRun(ctx, c, project, specresults.RunKey{Repository: listing.repository, RunID: run.RunID, Attempt: attempt})
			switch read {
			case runStopped, runCut:
				limit, where = runLimit, runWhere
				return errRunsEnded
			case runDone:
			default:
				windowOpen = true
			}
		}
		open = open || windowOpen
		if prefix = prefix && !windowOpen; prefix {
			through = windowUntil
		}
		if c.capped > capped {
			return errRunsCapped
		}
		return nil
	})
	switch {
	case errors.Is(err, errRunsEnded) && limit != nil:
		return runStopped, through, limit, where
	case errors.Is(err, errRunsEnded):
		return ended(), through, nil, ""
	case errors.Is(err, errRunsCapped):
		return runLeft, through, nil, ""
	case err == nil && open:
		return runAgain, through, nil, ""
	case err == nil:
		return runDone, through, nil, ""
	}
	if limited, ok := githubapp.AsRateLimit(err); ok {
		return runStopped, through, limited, "the owed listing of the " + listing.path + " runs of " + listing.repository
	}
	if ctx.Err() != nil {
		return ended(), through, nil, ""
	}
	if noRunsListed(err) {
		return runDone, through, nil, ""
	}
	githubreads.NoteFailure(ctx, err)
	slog.Warn("dispatch delivery: listed no owed CI-results runs of a workflow; a later pass lists them again",
		"repository", listing.repository, "path", listing.path, "error", err)
	return runAgain, through, nil, ""
}

// paceCIResults leaves ciResultsPace on the pass's clock before each call of GitHub the repair
// makes but its first (ciResultsCounts.calls), so a repair of one call takes no longer than that
// call. The end of the repair's context ends the pause, and the repair then ends before the call.
func (r *Reconcile) paceCIResults(ctx context.Context, c *ciResultsCounts) {
	if c.calls == 0 {
		return
	}
	_ = r.clock.Sleep(ctx, ciResultsPace)
}

// noRunsListed reports whether err, a listing's failure, says the repository has no run of the
// workflow to list, which is no failure of the repair: GitHub's 404, its answer for a workflow file
// the repository does not hold, and the App installed on no repository of its owner
// (githubapp.ErrNoInstallation).
func noRunsListed(err error) bool {
	var status *githubapp.StatusError
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.As(err, &status) && status.Status == http.StatusNotFound
}

// readRun reads attempt key.Attempt of run key.RunID for project, unless a read of it is recorded
// already (specresults.ReadOf), which costs no request, or the repair has read
// CIResultsReadsPerPass runs already, which leaves it to the next pass; and it counts what the read
// did. It answers what it made of the run (runRead): runStopped where the repair's context ended
// before the read began, runCut where it ended during the read, and at a rate limit runStopped with
// the limit and where.
func (r *Reconcile) readRun(ctx context.Context, c *ciResultsCounts, project string, key specresults.RunKey) (runRead, *githubapp.RateLimitError, string) {
	_, found, err := specresults.ReadOf(ctx, r.pool, key)
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return runStopped, nil, ""
		}
		c.failed++
		slog.Warn("dispatch delivery: did not read whether a CI-results run's read is recorded",
			"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "error", err)
		githubreads.NoteFailuref(ctx, "read whether the read of run %d attempt %d of %s is recorded: %w", key.RunID, key.Attempt, key.Repository, err)
		return runLeft, nil, ""
	case found:
		return runDone, nil, ""
	case c.read >= CIResultsReadsPerPass:
		c.capped++
		return runLeft, nil, ""
	}
	r.paceCIResults(ctx, c)
	if ctx.Err() != nil {
		return runStopped, nil, ""
	}
	c.calls++
	read, err := r.ciResults.Read(ctx, project, key)
	if err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			return runStopped, limited, fmt.Sprintf("run %d attempt %d of %s", key.RunID, key.Attempt, key.Repository)
		}
		if ctx.Err() != nil {
			return runCut, nil, ""
		}
		c.read++
		if errors.Is(err, ErrAttemptNotLatest) {
			return runSuperseded, nil, ""
		}
		c.failed++
		githubreads.NoteFailure(ctx, err)
		slog.Warn("dispatch delivery: did not read a CI-results run; a later pass reads it again",
			"repository", key.Repository, "run_id", key.RunID, "attempt", key.Attempt, "project", project, "error", err)
		return runAgain, nil, ""
	}
	c.read++
	switch read.Outcome {
	case specresults.ReadRecorded:
		c.recorded++
	case specresults.ReadRefused:
		c.refused++
	case CIRunPending:
		c.pending++
		return runAgain, nil, ""
	}
	return runDone, nil, ""
}
