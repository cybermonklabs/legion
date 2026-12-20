package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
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

// ciResultsRunsPerWindow is the most runs one window of a listing holds before the listing halves
// it (ListWorkflowRuns's maxRuns): one page of the listing. A small window keeps the listing's
// newest window, from whose start the next pass lists where this one read every run (readRunsOf),
// a page or so, so a pass lists little more than the runs created since the pass before; the cost
// is a page for each window the first listing of a process halves.
const ciResultsRunsPerWindow = 10

// ciResultsPaths is the two workflow files a pass lists the runs of, in the order it lists them.
var ciResultsPaths = [...]string{contracts.CIResultsPushPath, contracts.CIResultsPath}

// errRunsEnded ends a listing's walk (ListWorkflowRuns) where the pass's share or a rate limit
// ended the pass: before a page, or at a run the visit reached. errRunsCapped ends it after the
// window in which CIResultsReadsPerPass first left a run unread.
var (
	errRunsEnded  = errors.New("the CI-results repair pass ended in a listing of CI-results runs")
	errRunsCapped = errors.New("the CI-results repair pass read as many CI-results runs as one pass reads")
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
// recentUntil, readRecentRuns), and moves neither a watermark nor a sweep's position. Once an hour
// a pass also names each repository a project defaults to that the App is missing from (checkApp).
//
// Its collaborators are fields its caller sets, so a test passes its own; NewCIResultsRepair sets
// a deployment's. Only the delivery reconcile's pass runs it, one pass at a time.
type CIResultsRepair struct {
	// Pool reads the repositories projects default to, the projects that default to each, the
	// recorded reads of runs and the shared rate limits, and CIResults records through it.
	Pool *store.Pool
	// GitHub lists the runs and the jobs of an abandoned attempt, and the App's installations, as
	// the App whose webhook brings the runs' events.
	GitHub *githubapp.Client
	// Limits is the GitHub rate limits every Dispatch process shares (github_rate_limits). Nil
	// shares none: the pass then stops only at GitHub's own answers, which is what a test that is
	// not about limits wants.
	Limits *ratelimit.Store
	// CIResults reads one run and records its results, on GitHub. Nil reads and lists no run,
	// which is a test's repair that is not about those runs.
	CIResults *CIResults
	// Logger takes the one INFO line each pass writes and the WARN lines of what it skipped. It is
	// required.
	Logger *slog.Logger
	// Pace is the pause a pass leaves between two requests to GitHub (CIResultsRequestPace). Zero
	// waits for nothing.
	Pace time.Duration

	// now is the repair's clock (clock), and time.Now when it is nil, which is every repair but a
	// test's. The windows a pass lists, its watermarks and the hourly check of the App read it; a
	// pass's bound and pacing gaps are passClock's.
	now func() time.Time
	// passClock owns a pass's bound and pacing gaps. Nil uses clock.Real.
	passClock clock.Clock
	// appCheckedAt is when a pass last compared the repositories projects default to with the
	// App's installations (checkApp).
	appCheckedAt time.Time
	// ciRuns is the state of each listing of a CI-results workflow's runs of a repository: its
	// watermark, the creation time a pass lists that workflow's runs from (readRunsOf), never before
	// CIResultsRetention ago, an unfinished sweep's resume position, when a listing last finished a
	// sweep of CIResultsSweepReach, and whether the process's listing of the runs created in its
	// recent window (recentSince, recentUntil) has finished (readRecentRuns). It is in memory
	// alone, so a process's first pass sweeps once.
	ciRuns map[ciRunsKey]ciRunsListing
	// queuedJobs is what each listing of the jobs of an attempt GitHub held queued past
	// CIResultsQueueLimit answered (abandonedRun): a job, no job, or 404. It holds only such
	// attempts, a handful, in memory alone, so a process lists each one's jobs once and names each
	// abandoned one once.
	queuedJobs map[specresults.RunKey]jobsAnswer
	// recentSince and recentUntil are the window of creation times this process's recent listings
	// list (readRecentRuns), every one of them, a retry in a later pass included.
	//
	// recentSince is CIResultsRecentReach and one loop period before the process's first repair
	// pass began, set as that pass begins (pass). The delivery reconcile's loop ticks first within
	// one period of its start (duty.RunJittered), so the window opens about an hour before the loop
	// started. recentUntil is where the first pass that reaches the recent listings begins its
	// runs, set then (readRecentRuns). With both ends fixed, a listing that keeps failing costs a
	// page a pass and its window never grows.
	//
	// A run created before the window opens is the sweep's to list, and so is one created after it
	// closes that this process did not hear of by its event and the listing from the watermark
	// does not list. A run before the window can be a later attempt of an older run, which keeps
	// that run's creation time, a scheduled run that lasted longer than the hour, or, where the
	// lease came to this process many periods after it started, any run of the hour before it
	// started.
	recentSince, recentUntil time.Time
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

// ciRunsKey is one workflow's runs of one repository, whose listing a pass keeps the state of
// (CIResultsRepair.ciRuns).
type ciRunsKey struct {
	repository, path string
}

// ciRunsListing is what a process keeps of the listings of one workflow's runs of one repository:
// from, the watermark, the creation time the next listing starts at outside a sweep (advance);
// resume, the creation time an unfinished sweep goes on from (sweepTo), zero where none is
// unfinished; sweptAt, when a sweep last finished its range (CIResultsSweepInterval), zero
// before the process's first has; and recent, whether the process's listing of the runs created in
// its recent window (CIResultsRepair.recentSince, recentUntil) has finished (readRecentRuns).
type ciRunsListing struct {
	from, resume, sweptAt time.Time
	recent                bool
}

// ciResultsRepository is one repository a project defaults to whose CI-results runs a pass lists
// (readCIResultsRuns): the first project by key that defaults to it, and its owner and name as
// the pass lists them.
type ciResultsRepository struct {
	project, owner, name string
}

// ciResultsCounts is what one pass did, as its one log line reports it (report).
type ciResultsCounts struct {
	// deadline says the pass's own share of the reconcile's pass ended it, so the runs it did not
	// reach are the next pass's.
	deadline bool
	// runCalls counts the calls the pass made of GitHub for CI-results runs: each page of a
	// listing, each read of one run, which sends several requests, and each listing of the jobs of
	// a run GitHub held queued past CIResultsQueueLimit (abandonedRun). The pass paces each of them
	// (pace). runPages counts the pages alone.
	runCalls int
	runPages int
	// runsListed counts the completed CI-results runs the pass listed: a run that the hour's listing
	// (readRecentRuns) and the sweep or the listing from the watermark (readRunsOf) both list in one
	// pass is counted by each. runsRead counts those of them whose latest attempt no read was
	// recorded of, which it read (CIResults.Read). Of the runs read, runsRecorded is those whose
	// read recorded the run's results, runsRefused those whose read refused the run and
	// runsPending those GitHub had not completed; a run another reader recorded in between is none
	// of these. runsFailed counts the runs whose read failed, those whose record of a read the pass
	// could not ask for and those queued past CIResultsQueueLimit whose jobs it could not list, and
	// runsCapped the runs no read was recorded of that the pass left unread once it had read
	// CIResultsReadsPerPass: each waits for the next pass. runsAbandoned counts the runs it moved
	// past unread because GitHub left them queued with no job, and runsNotFound those it moved past
	// because GitHub answered 404 for the jobs of one it left queued (abandonedRun), each time a
	// listing lists one.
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

// ciResultsStop is the rate limit that ended a pass: the scope it was found or answered under, and
// when GitHub will take a request under it again.
type ciResultsStop struct {
	scope string
	until time.Time
}

// ended is the failure a pass notes on the reconcile's attempt (githubreads) when this limit ended
// it: the limit's scope and end, and where, which says how far the pass had read.
func (s *ciResultsStop) ended(where string) error {
	return fmt.Errorf("a GitHub rate limit on %s in force until %s ended the CI-results repair pass %s",
		s.scope, s.until.UTC().Format(time.RFC3339), where)
}

// pass is one repair pass, bounded at until on the repair's deadline clock, the zero time for no
// end (Reconcile.ciResultsUntil). period is the interval the delivery reconcile's loop ticks on,
// from which the process's first pass opens its recent window (recentSince). It logs its one INFO
// line however it ends.
//
// A limit in force on the App ends the pass before it reads GitHub: the App's budget is shared,
// and a process that waits out a limit another met is why the limit is recorded at all. A pass
// whose bound has passed before it begins reads nothing. Otherwise it checks the App's
// installations (checkApp) and reads the CI-results runs (readCIResultsRuns). A limit that ended
// the pass is noted on the reconcile's attempt at reading GitHub (githubreads); one GitHub answered
// is noted already by the client, and stays the cause.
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

// bound is ctx ending at until on the repair's deadline clock, or with no end of its own where
// until is the zero time.
func (r *CIResultsRepair) bound(ctx context.Context, until time.Time) (context.Context, context.CancelFunc) {
	if until.IsZero() {
		return context.WithCancel(ctx)
	}
	return r.deadlineClock().WithDeadline(ctx, until)
}

// report writes the one INFO line a pass logs: whether a rate limit ended it (rate_limited, and
// the limit's rate_limit_scope and rate_limit_until), whether its own bound ended it
// (deadline_reached) and how long it took; then the pages of the listings it asked GitHub for
// (ci_results_run_pages), the completed runs those listed (ci_results_runs_listed), those it read
// because no read of their latest attempt was recorded (ci_results_runs_read), and of those the
// reads that recorded the run's results (ci_results_runs_recorded), refused the run
// (ci_results_runs_refused), found it not completed (ci_results_runs_pending) or failed
// (ci_results_runs_failed), the runs it left unread once it had read CIResultsReadsPerPass
// (ci_results_runs_capped), and the runs it moved past because GitHub left them queued with no job
// (ci_results_runs_abandoned) or answered 404 for the jobs of one it left queued
// (ci_results_runs_not_found). Each read is also recorded once, with its outcome, in
// spec_check_run_reads.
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

// readCIResultsRuns reads each CI-results run an event missed.
// For each repository a project defaults to (projectDefaults), lowercased, each once, it lists
// the runs of each of the two CI-results workflows created at or after that listing's watermark,
// never before CIResultsRetention ago, or, once each CIResultsSweepInterval, from
// CIResultsSweepReach ago, the longest a run can hold a fresh report after its creation, a sweep a
// later pass goes on with from where it stopped (readRunsOf), and reads each completed run whose
// latest attempt no read is recorded of (specresults.ReadOf) with the reader of CI-results runs
// (CIResults.Read), for the first project by key that defaults to the repository
// (specresults.DefaultRepositoryProjects): the read refuses a run of a repository two projects
// default to, naming them. It reads at most CIResultsReadsPerPass runs, and lists nothing more
// once it has.
//
// A process's first listing of each workflow of each repository is a sweep, which walks its
// windows oldest first and would reach the runs created just before the process started only
// after every older window. So before any listing from a watermark or a sweep, it lists, for
// every repository and workflow, the runs of the process's recent window (recentSince and
// recentUntil), once in the process's life (readRecentRuns), and reads those whose latest
// attempt no read is recorded of. That listing moves neither a watermark nor a sweep's resume
// position, so the listings from the watermark miss no run and the sweep still lists every run of
// CIResultsSweepReach in the passes after; its reads count among the CIResultsReadsPerPass of the
// pass; and a run it recorded costs the sweep no request when the sweep lists it again, its read
// being recorded.
//
// The pass's bound ends each page of a listing and each read where it stands (cutShort), a limit
// in force on the App before it, or one GitHub answers it with, ends the pass at the listing or the
// run it reached, and the pass leaves its pace before each (pace). A run it did not reach is the
// next pass's. A listing or a read that fails otherwise is named at WARN and noted on the
// reconcile's attempt (githubreads), and the pass goes on with the next. It answers the limit that
// ended the pass, with where.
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
			// The repositories before this one are listed, as they were before it was asked of.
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
	// The recent runs of every workflow of every repository first, then every listing from its
	// watermark or its sweep.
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

// readRecentRuns lists the runs of path of owner/name created in the process's recent window
// (recentSince and recentUntil), and reads each completed one whose latest attempt no read is
// recorded of, for project (listRuns); where no pass has set the window's end, it sets it at until,
// where this pass's CI-results runs began. It is the process's first listing of that workflow's
// runs of that repository, made before any listing from a watermark or a sweep
// (readCIResultsRuns). It moves neither the watermark nor the sweep's resume position: a run it
// leaves unread, unfinished or unreached is one the listing from the watermark and the sweep list
// as they would without it, and one it reads is a run whose read the sweep then finds recorded.
// Each read counts among the CIResultsReadsPerPass of the pass.
//
// It is made once in the process's life for each workflow of each repository: once it finishes
// (listRuns), the listing's state remembers that (ciRunsListing.recent) and no later pass makes
// it; one that did not finish is made again at the next pass, over the same window. ended reports
// that the pass ends here: at its bound, or at the limit at, where.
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

// recentListed remembers that the process's listing of key's recent runs finished
// (readRecentRuns), so no later pass makes it again.
func (r *CIResultsRepair) recentListed(key ciRunsKey) {
	state := r.ciRuns[key]
	state.recent = true
	remember(&r.ciRuns, key, state)
}

// readRunsOf lists the runs of path of owner/name created from the listing's watermark, or from
// CIResultsRetention before until where the watermark is earlier or the process has none, to
// until, and reads each completed one whose latest attempt no read is recorded of, for project
// (readCIResultsRuns); a sweep starts the listing earlier (below). ended reports that the pass ends
// here: at its bound, or at the limit at, where.
//
// The listing walks its windows oldest first and reads each window's runs oldest first
// (listRuns), so the runs a pass did not reach are all newer than those it read. After each
// window it finished it moves the watermark on (advance): to the creation time of the oldest run it
// has seen that it did not finish, one not completed, one whose read was pending or failed, or one
// CIResultsReadsPerPass left unread, so the next pass lists that run again; and where it finished
// every run it has seen, to the start of the window it just finished, so the next pass lists the
// newest window again and a run GitHub lists late in it is not missed. A run GitHub abandoned
// (abandonedRun) counts as finished. A window the pass's bound or a rate limit cut short moves
// nothing, so the next pass goes on from the last window this one finished; the window in which
// CIResultsReadsPerPass first left a run unread is the last it lists, so the watermark stops at
// that run, the oldest the cap left.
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
// runs from then. Until then each pass's listing starts at the position, so a sweep the pass's
// bound, a rate limit or the cap cut short, or one that left a run pending or unread after a
// failed read, goes on from where it stopped before the runs from the watermark. The watermark,
// the position and the sweep's time are held in memory alone: a process's first listing, a new
// holder of the delivery reconcile's lease's among them, is a sweep, and lists every run of
// CIResultsSweepReach again.
func (r *CIResultsRepair) readRunsOf(ctx context.Context, c *ciResultsCounts, project, owner, name, path string, until time.Time) (at *ciResultsStop, where string, ended bool) {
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

// listRuns lists key's runs, those of the workflow at key.path of owner/name created from since
// to until, its windows oldest first (ListWorkflowRuns), and reads each completed one whose latest
// attempt no read is recorded of, for project (readRun), each window's runs oldest first. Each
// page is held as readCIResultsRuns says, and a rate limit that ends the pass before a page or in
// GitHub's answer to one ends it at listing, the listing's name. After each window it finished it
// runs afterWindow, where that is not nil, with the window's end and open, the creation time of
// the oldest run the listing has seen and not finished, one not completed that GitHub did not
// abandon (abandonedRun) or one readRun did not finish, zero for none. The window in which
// CIResultsReadsPerPass first left a run unread is the last it lists. A listing that fails
// otherwise is noted on the reconcile's attempt (githubreads) and named at WARN with warning as
// the line's message, unless the failure says the repository has no run of the workflow to list
// (noRunsListed).
//
// finished reports that the listing walked every window, or that the repository has no run of the
// workflow to list: one the pass's bound, a rate limit or CIResultsReadsPerPass cut short, or one
// that failed, is not finished. ended reports that the pass ends here: at its bound, or at the
// limit at, where.
func (r *CIResultsRepair) listRuns(ctx context.Context, c *ciResultsCounts, project, owner, name string, key ciRunsKey, since, until time.Time, listing, warning string, afterWindow func(windowUntil, open time.Time)) (finished bool, at *ciResultsStop, where string, ended bool) {
	// open is afterWindow's open, and capped how many runs the cap had left before this listing.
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

// advance moves key's watermark on after a listing from since finished a window (readRunsOf): to
// open, the creation time of the oldest run the listing saw and did not finish, or to windowStart,
// the start of the window it finished, where it finished every run it saw. It never moves the
// watermark back, nor below since, where the listing started.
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

// sweepTo moves key's sweep on after its listing finished a window that ends at windowUntil
// (readRunsOf): its resume position goes to open, the creation time of the oldest run the listing
// saw and did not finish, or, where it finished every run it saw, to windowUntil. Neither is
// before the listing's start, the position it resumed from or CIResultsSweepReach before now,
// whichever is later, so the position never moves back and never before the sweep's reach. Once
// the position reaches ordinary, where the listing from the watermark started, the sweep has
// finished its range: it holds no position and is recorded as swept at now, and sweepTo answers
// that it has.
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

// latestAttempt is the attempt of run GitHub names its latest; GitHub names every run's attempt,
// and one it named none of is its first.
func latestAttempt(run FetchedRun) int64 {
	if run.RunAttempt == nil {
		return 1
	}
	return int64(*run.RunAttempt)
}

// jobsAnswer is what GitHub answered a listing of the jobs of an attempt it held queued past
// CIResultsQueueLimit (abandonedRun), which a process keeps for each such attempt
// (CIResultsRepair.queuedJobs).
type jobsAnswer int

const (
	// jobsListed is GitHub listing a job of the attempt, which may still run.
	jobsListed jobsAnswer = iota
	// noJob is GitHub listing no job of the attempt.
	noJob
	// runNotFound is GitHub answering 404, as it does for a run deleted since the listing.
	runNotFound
)

// reason is the reason the line that names an abandoned attempt gives (abandonedRun).
func (a jobsAnswer) reason() string {
	if a == runNotFound {
		return "run_not_found"
	}
	return "no_job"
}

// abandonedRun reports whether GitHub abandoned key's attempt of run, which the listing found not
// completed, of owner/name: the attempt has been queued longer than CIResultsQueueLimit, and GitHub
// lists no job of it, or answers 404 for its jobs, as it does for a run deleted since the listing.
// The listing moves past such a run unread, as one it finished (listRuns), and the pass counts it
// by which of the two it was. GitHub's run object carries no count of its jobs, so the answer
// costs a listing of the attempt's jobs, paced and limited as a read of a run is, once in the
// process's life for each such attempt (CIResultsRepair.queuedJobs); the process names each
// abandoned attempt at WARN that once, with the reason. A listing of the jobs that fails otherwise
// counts the run failed and leaves it to hold the listing, as a failed read of a run does, and the
// next pass asks again. stopped reports that the pass ends at the run: at its bound, or at the
// limit at, where.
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

// limited reads the shared GitHub rate limits and reports the limit in force on the scopes it is
// given, nil when none is. A read that fails leaves the pass to GitHub's own answers, as
// githubapp.Client's own read before every request does: the limits are the database's, and
// GitHub still answers each process's requests with the limit.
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

// stopAt is the stop a GitHub error ends the pass at, and nil for every other error.
// githubapp.Client records GitHub's own limit in the shared ledger, so the pass records nothing
// here; scope is what the request was budgeted under, which a limit GitHub answered with rather
// than one already held does not carry. The stop ends the limit's wait after the repair's clock
// (clock), the clock a test sets, so the end the pass line names is a moment of the test's own.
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

// pace leaves the pause between requests GitHub asks a poller for (Pace) before each call of the
// pass but its first (ciResultsCounts.runCalls), so a pass of one call takes no longer than that
// call.
func (r *CIResultsRepair) pace(ctx context.Context, c *ciResultsCounts) {
	if r.Pace <= 0 || c.runCalls == 0 {
		return
	}
	_ = r.deadlineClock().Sleep(ctx, r.Pace)
}

// cutShort reports whether the pass's time is up: its own bound has passed, or the reconcile's
// caller cancelled it. The pass ends where it stands on either, and logs the one line every pass
// logs. It is also what tells a failed read that is the pass's own ending from one that is the
// run's own fault: a request the ending killed is named at no WARN, and the run is left as it was.
func (r *CIResultsRepair) cutShort(ctx context.Context, c *ciResultsCounts) bool {
	if ctx.Err() == nil {
		return false
	}
	// Only the pass's own bound is the deadline the line reports: a cancelled caller is the
	// process going down, which is not a pass that ran out of its share.
	c.deadline = c.deadline || errors.Is(ctx.Err(), context.DeadlineExceeded)
	return true
}

// remember writes one entry of a map the repair keeps between passes, making the map on the first
// entry there is.
func remember[K comparable, V any](held *map[K]V, key K, value V) {
	if *held == nil {
		*held = make(map[K]V, 1)
	}
	(*held)[key] = value
}

// clock is the repair's clock (CIResultsRepair.now).
func (r *CIResultsRepair) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// deadlineClock supplies a pass's bound and pacing gaps. A test can set passClock to advance them
// together; nil keeps the real clock and its timer semantics.
func (r *CIResultsRepair) deadlineClock() clock.Clock {
	if r.passClock != nil {
		return r.passClock
	}
	return clock.Real()
}
