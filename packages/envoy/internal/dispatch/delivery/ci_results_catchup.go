package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// CIResultsCatchUpCaller is the caller kind of every call to GitHub the CI-results catch-up of the
// delivery reconcile's pass makes (githubrate.WithCaller), which the rate reading counts the
// process's own calls by: its listing of the CI-results runs of a range a row of
// ci_results_catchups requests, and its reads of the runs in that range that no read is recorded
// of.
const CIResultsCatchUpCaller = "ci_results_catchup"

// CIResultsCatchUpReadsPerPass is the most open gaps of a catch-up request one pass of the delivery
// reconcile reads; the gaps it leaves are the next pass's, those whose run started within
// CIResultsRetentionMargin of CIResultsRetention first, then the least recently tried. The pass's
// requests are bounded on their own (CIResultsCatchUpRequestsPerPass), since a read is several
// requests: the run, a push run's caller file, the spec directory and one read for each spec file,
// the attempt's jobs, and for each reporting job its artifacts, its zip and the workflow file it
// ran, about 4 + F + 3J requests for F spec files and J reporting jobs.
const CIResultsCatchUpReadsPerPass = 2

// CIResultsCatchUpRequestsPerPass is the most requests to GitHub the catch-up of one delivery
// reconcile pass sends. Each try of each request counts, its installation lookups, token mints,
// retries and redirects among them (githubapp.WithRESTRequestPermit), and the one past the bound is
// refused before it is sent. The listing's pages and the reads share the bound: once it is spent
// the pass starts no page and no read, and a listing it cuts short goes on from its last whole
// window in the next pass, with no failure counted. A read it cuts short goes on in the next pass
// too: the reader keeps in Postgres each answer of a read that does not change (the spec
// directory's listing at the run's commit, each spec file by its blob, a push run's caller file,
// the completed attempt's jobs, each reporting job's artifact and report, each check run and the
// workflow file the job ran) as it gets it (CIResults, ci_results_read_answers), so the next pass's
// read of the gap asks GitHub only for what the last one did not get, after a restart too, and a
// run whose read takes more requests than this, 4 + F + 3J > 60 (more than about 44 spec files with
// 4 reporting jobs), is read over several passes. A read that keeps no new answer counts as stuck
// (CIResultsCatchUpTries), so a single answer that takes more than this, which no pass can get,
// closes its gap as failed. At CIResultsCatchUpPace apart 60 requests take at least 30 seconds,
// half of the catch-up's share of a pass (CIResultsCatchUpShare), and the delivery reconcile's 12
// passes an hour send at most 720, under a sixth of an installation's 5,000 an hour.
const CIResultsCatchUpRequestsPerPass = 60

// CIResultsCatchUpPace is the pause the catch-up leaves on the reconcile's clock (Reconcile.clock's
// Sleep) before each request to GitHub of its pass but the first, each try of each request counted
// as CIResultsCatchUpRequestsPerPass counts them. Two requests a second is the pace the webhook
// redelivery sweep keeps; GitHub budgets the App, not a process, and asks a poller to send its
// requests one after another.
const CIResultsCatchUpPace = 500 * time.Millisecond

// CIResultsCatchUpShare is how much of the delivery reconcile's tick interval the catch-up of one
// pass may take: one part in CIResultsCatchUpShare from the catch-up's start, on the reconcile's
// clock, a minute of a 5-minute pass, the share the timed CI-results repair this catch-up replaced
// kept. At its end the catch-up starts no request and a request in flight ends; a listing it cuts
// short goes on from its last whole window in the next pass, and the steps after the catch-up read
// GitHub in the rest of the pass.
const CIResultsCatchUpShare = 5

// CIResultsCatchUpTries is how many times in a row a catch-up request's listing, one try a pass, or
// the read of one of its gaps may fail or stay stuck before the catch-up gives it up: a request
// whose listing failed that often ends (ci_results_catchups.ended = listing_failed), and a gap whose
// read made no progress that often closes as failed, so a request GitHub always refuses never holds
// back the requests after it. A read makes progress when it keeps a new answer in Postgres
// (ci_results_read_answers), counted there and so across restarts; a try of a read that neither
// finishes nor keeps a new answer counts one, and one that keeps a new answer sets the count back
// to 0. A rate limit counts as no failure, and neither does a listing the pass's bounds cut short
// (CIResultsCatchUpRequestsPerPass, CIResultsCatchUpShare), nor a read they cut short that did not
// begin the pass's requests; a read that finds the run not completed sets a gap's count back to 0.
// Each give-up, a gap closed failed or abandoned or a request ended, logs one ERROR line and counts
// one in envoy_dispatch_ci_results_catchup_failed_total with its reason (Reconcile.CountLostEnvelopes).
const CIResultsCatchUpTries = 5

// CIResultsQueueLimit is how long the catch-up lets the latest attempt of a gap's run stay queued
// before it asks GitHub whether the attempt has any job: a margin this code chooses, since GitHub
// documents no time within which it gives a queued run its jobs, and no queue limit for a job on
// its own hosted runners, which the CI-results workflows run on; the one queue limit its Actions
// limits give is a self-hosted runner's job's, 24 hours. An attempt still queued with no job a day
// after it started is one GitHub left so, possibly for good, and its gap closes as abandoned, so it
// does not hold its request open and the requests after it back.
const CIResultsQueueLimit = 24 * time.Hour

// CIResultsRetention is how long each job of ci-results.yaml keeps its report artifact after it
// uploads it, past which a read of the attempt finds no report to record.
const CIResultsRetention = 7 * 24 * time.Hour

// CIResultsRetentionMargin is how long before CIResultsRetention the delivery reconcile counts
// CI-results debt at risk: an owed CI-results envelope received, or an open catch-up gap whose run's
// latest attempt started, CIResultsRetention less this long ago or earlier. Each pass that finds
// such debt logs one ERROR line naming it, and the debt younger than CIResultsRetention is read
// first: the owed replay takes those envelopes before the others due, and the catch-up takes a
// request holding such a gap before the others, and that gap before the request's others. A day is
// 288 passes of the catch-up's 2 reads, and 24 tries at the owed replay's longest backoff (an hour),
// before the reports expire.
const CIResultsRetentionMargin = 24 * time.Hour

// CIResultsRerunLimit is how long after a run's creation GitHub lets it be re-run: "You can re-run
// a workflow run, all failed jobs in a workflow run, or specific jobs in a workflow run up to 30
// days after its initial run" (GitHub's Re-running workflows and jobs). A re-run keeps the run's
// creation time and moves its updated_at, so the catch-up's listing reaches this long, and
// CIResultsRunTimeLimit more, before a request's since for the runs that changed in its range.
const CIResultsRerunLimit = 30 * 24 * time.Hour

// CIResultsRunTimeLimit is the longest one attempt of a run can last: GitHub's Actions limits give
// a workflow run's run time as "35 days / workflow run. If a workflow run reaches this limit, the
// workflow run is cancelled." They do not say whether a re-run attempt starts that period again, so
// the catch-up takes the worst case: an attempt that started CIResultsRerunLimit after its run's
// creation changes the run until this long after its start.
const CIResultsRunTimeLimit = 35 * 24 * time.Hour

// CIResultsCatchUpRange is the longest range of one catch-up request (the check
// ci_results_catchups_range), and how far before a request's until its listing reaches at most:
// the longest a run can hold a report to record after its creation, a re-run that starts
// CIResultsRerunLimit after the run's creation, lasts CIResultsRunTimeLimit and keeps its report
// CIResultsRetention, 72 days. A loss longer than that is requested in rows of this length.
const CIResultsCatchUpRange = CIResultsRerunLimit + CIResultsRunTimeLimit + CIResultsRetention

// CIResultsDeliveryReach is how long before Dispatch receives a CI-results workflow_run event the
// run it names may have last changed: GitHub keeps a webhook delivery for 3 days, and the webhook
// redelivery sweep sends again, within them, a delivery the listener missed. A catch-up Dispatch
// requests for a loss starts this long before the last moment its events are known applied: the
// delivery durable's caught_up_at (merge_window_event_stream), or the receipt of the envelope it
// dropped.
const CIResultsDeliveryReach = 72 * time.Hour

var ciResultsPaths = [...]string{contracts.CIResultsPushPath, contracts.CIResultsPath}

const (
	catchUpRunNotFound    = "run_not_found"
	catchUpNotLatest      = "attempt_not_latest"
	catchUpFailed         = "failed"
	catchUpListingFailed  = "listing_failed"
	catchUpNoProject      = "no_project"
	catchUpNotARepository = "not_a_repository"
	catchUpNotInstalled   = "not_installed"
	catchUpAbandoned      = "abandoned"
)

var catchUpGiveUps = [...]string{catchUpFailed, catchUpAbandoned, catchUpListingFailed, catchUpNotInstalled, catchUpNoProject, catchUpNotARepository}

const (
	ciResultsLossStreamRecreated = "stream_recreated"
	ciResultsLossDurableBehind   = "durable_behind"
	ciResultsLossDurableAtTip    = "durable_created_at_tip"
	ciResultsLossMessagesLost    = "messages_lost"
	ciResultsLossOwedUnsaved     = "owed_unsaved"
	ciResultsLossOwedExpired     = "owed_expired"
	ciResultsLossRunMissing      = "run_missing"
)

var (
	errCatchUpRequestsSpent = errors.New("the CI-results catch-up has sent the requests a pass allows it")
	errCatchUpDeadline      = errors.New("the CI-results catch-up's share of the pass is spent")
	errCatchUpGone          = errors.New("the CI-results catch-up request is gone")
	errCatchUpNotStored     = errors.New("the CI-results catch-up did not store what its listing found")
)

type ciResultsCatchUp struct {
	repo          string
	requestedAt   time.Time
	since, until  time.Time
	listingPath   string
	listedThrough *time.Time
	enumerated    bool
	gaps, open    int
	reads, left   int
	ended         string
}

type ciResultsGap struct {
	RunID   int64
	Attempt int64
}

type catchUpPass struct {
	clock    pageClock
	requests int
	refused  bool
}

func (p *catchUpPass) permit(ctx context.Context) error {
	if p.spent() {
		p.refused = true
		return errCatchUpRequestsSpent
	}
	if p.requests > 0 {
		if err := p.clock.Sleep(ctx, CIResultsCatchUpPace); err != nil {
			return err
		}
	}
	p.requests++
	return nil
}

func (p *catchUpPass) spent() bool {
	return p.requests >= CIResultsCatchUpRequestsPerPass
}

func (p *catchUpPass) cut(ctx context.Context) bool {
	return p.refused || errors.Is(context.Cause(ctx), errCatchUpDeadline)
}

func (r *Reconcile) catchUpCIResults(outer context.Context) {
	var request ciResultsCatchUp
	err := r.pool.QueryRow(outer, `
		select c.repo, c.requested_at, c.since, c.until, coalesce(c.listing_path, ''), c.listed_through,
			c.enumerated_at is not null, coalesce(c.gaps, 0), coalesce(c.open, 0)
		from ci_results_catchups c where c.enumerated_at is null or c.open > 0
		order by exists (select from ci_results_catchup_gaps g
				where g.repo = c.repo and g.requested_at = c.requested_at and g.closed_at is null
					and g.run_started_at <= now() - $1::interval and g.run_started_at > now() - $2::interval) desc,
			(c.enumerated_at is null and c.since <= now() - $1::interval and c.until > now() - $2::interval) desc,
			c.requested_at, c.repo
		limit 1`, CIResultsRetention-CIResultsRetentionMargin, CIResultsRetention).
		Scan(&request.repo, &request.requestedAt, &request.since, &request.until, &request.listingPath, &request.listedThrough,
			&request.enumerated, &request.gaps, &request.open)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return
	case err != nil:
		if outer.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up read no request", "error", err)
		}
		return
	}
	pass := &catchUpPass{clock: r.clock}
	ctx, cancel := r.clock.WithTimeoutCause(githubapp.WithRESTRequestPermit(githubrate.WithCaller(outer, CIResultsCatchUpCaller), pass.permit),
		r.tickInterval()/CIResultsCatchUpShare, errCatchUpDeadline)
	defer cancel()
	r.catchUp(ctx, outer, pass, &request)
	r.logger().Info("dispatch delivery: CI-results catch-up", "repo", request.repo,
		"requested_at", request.requestedAt.UTC().Format(time.RFC3339Nano), "since", request.since.UTC().Format(time.RFC3339),
		"enumerated", request.enumerated, "gaps", request.gaps, "open", request.open, "reads", request.reads, "left", request.left,
		"requests", pass.requests, "ended", request.ended)
}

func (r *Reconcile) catchUp(ctx, outer context.Context, pass *catchUpPass, request *ciResultsCatchUp) {
	repository := strings.ToLower(request.repo)
	owner, name, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		r.endCatchUp(outer, request, catchUpNotARepository, "why", "GitHub does not allow the repository's name", "error", err)
		return
	}
	projects, err := specresults.DefaultRepositoryProjects(outer, r.pool, repository)
	if err != nil {
		if outer.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up read no project the repository is the default of", "repo", request.repo, "error", err)
		}
		return
	}
	if len(projects) == 0 {
		r.endCatchUp(outer, request, catchUpNoProject, "why", "no project defaults to the repository")
		return
	}
	if !request.enumerated && !r.enumerateCatchUp(ctx, outer, pass, request, owner, name, repository) {
		return
	}
	r.readCatchUpGaps(ctx, outer, pass, request, projects[0], repository, owner, name)
}

func (r *Reconcile) enumerateCatchUp(ctx, outer context.Context, pass *catchUpPass, request *ciResultsCatchUp, owner, name, repository string) bool {
	reach := request.since.Add(-(CIResultsRerunLimit + CIResultsRunTimeLimit))
	if floor := request.until.Add(-CIResultsCatchUpRange); floor.After(reach) {
		reach = floor
	}
	if whole := reach.Truncate(time.Second); whole.Before(reach) {
		reach = whole.Add(time.Second)
	}
	first := max(slices.Index(ciResultsPaths[:], request.listingPath), 0)
	for _, path := range ciResultsPaths[first:] {
		from := reach
		if path == request.listingPath && request.listedThrough != nil {
			from = request.listedThrough.Add(time.Second)
		}
		if !from.Before(request.until) {
			continue
		}
		err := walkWholeWorkflowRuns(ctx, r.clock, r.github, owner, name, path, "", from, request.until, githubapp.MaxWorkflowRunsPage,
			func(windowUntil time.Time, runs []FetchedRun) error {
				return r.recordCatchUpWindow(outer, request, repository, path, windowUntil, runs)
			})
		if noRunsListed(err) {
			err = r.recordCatchUpWindow(outer, request, repository, path, request.until, nil)
		}
		if err != nil {
			r.catchUpListingFailed(ctx, outer, pass, request, path, err)
			return false
		}
	}
	return r.finishCatchUpListing(outer, request)
}

func (r *Reconcile) recordCatchUpWindow(ctx context.Context, request *ciResultsCatchUp, repository, path string, windowUntil time.Time, runs []FetchedRun) error {
	var runIDs, attempts []int64
	var started []*time.Time
	for _, run := range runs {
		if !run.CreatedAt.Before(request.until) || run.CreatedAt.Before(request.since) && run.UpdatedAt.Before(request.since) {
			continue
		}
		key := specresults.RunKey{Repository: repository, RunID: run.RunID, Attempt: latestAttempt(run)}
		_, stored, err := specresults.ReadOf(ctx, r.pool, key)
		if err != nil {
			return fmt.Errorf("%w: read whether run %d attempt %d is recorded: %w", errCatchUpNotStored, key.RunID, key.Attempt, err)
		}
		if !stored {
			runIDs, attempts, started = append(runIDs, key.RunID), append(attempts, key.Attempt), append(started, attemptStartedAt(run))
		}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", errCatchUpNotStored, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	tag, err := tx.Exec(ctx, `
		update ci_results_catchups set listing_path = $3, listed_through = $4, listing_failures = 0
		where repo = $1 and requested_at = $2 and enumerated_at is null`,
		request.repo, request.requestedAt, path, windowUntil)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", errCatchUpNotStored, err)
	case tag.RowsAffected() == 0:
		return errCatchUpGone
	}
	if len(runIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			insert into ci_results_catchup_gaps (repo, requested_at, run_id, attempt, run_started_at)
			select $1::text, $2::timestamptz, gap.run_id, gap.attempt, gap.started
			from unnest($3::bigint[], $4::bigint[], $5::timestamptz[]) as gap(run_id, attempt, started)
			on conflict do nothing`, request.repo, request.requestedAt, runIDs, attempts, started); err != nil {
			return fmt.Errorf("%w: %w", errCatchUpNotStored, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: %w", errCatchUpNotStored, err)
	}
	request.listingPath, request.listedThrough = path, &windowUntil
	return nil
}

func (r *Reconcile) finishCatchUpListing(ctx context.Context, request *ciResultsCatchUp) bool {
	err := r.pool.QueryRow(ctx, `
		update ci_results_catchups c set enumerated_at = now(),
			gaps = (select count(*) from ci_results_catchup_gaps g where g.repo = c.repo and g.requested_at = c.requested_at),
			open = (select count(*) from ci_results_catchup_gaps g where g.repo = c.repo and g.requested_at = c.requested_at and g.closed_at is null)
		where c.repo = $1 and c.requested_at = $2 and c.enumerated_at is null
		returning c.gaps, c.open`, request.repo, request.requestedAt).Scan(&request.gaps, &request.open)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, pgx.ErrNoRows) {
			r.logger().Warn("dispatch delivery: CI-results catch-up did not record the end of its listing; the next pass records it",
				"repo", request.repo, "error", err)
		}
		return false
	}
	request.enumerated = true
	return true
}

func (r *Reconcile) catchUpListingFailed(ctx, outer context.Context, pass *catchUpPass, request *ciResultsCatchUp, path string, cause error) {
	switch {
	case pass.cut(ctx):
		r.logger().Info("dispatch delivery: the pass's bounds ended the CI-results catch-up's listing; the next pass goes on from its last whole window",
			"repo", request.repo, "path", path, "error", cause)
		return
	case outer.Err() != nil, errors.Is(cause, errCatchUpGone):
		return
	case errors.Is(cause, errCatchUpNotStored):
		r.logger().Warn("dispatch delivery: CI-results catch-up did not store a window of its listing; the next pass lists it again",
			"repo", request.repo, "path", path, "error", cause)
		return
	case errors.Is(cause, githubapp.ErrNoInstallation):
		r.endCatchUp(outer, request, catchUpNotInstalled, "why", "the App is not installed on the repository", "path", path, "error", cause)
		return
	}
	githubreads.NoteFailure(ctx, cause)
	if _, limited := githubapp.AsRateLimit(cause); limited {
		r.logger().Warn("dispatch delivery: a GitHub rate limit ended the CI-results catch-up's listing; the next pass goes on from its last whole window",
			"repo", request.repo, "path", path, "error", cause)
		return
	}
	var failures int
	if err := r.pool.QueryRow(outer, `
		update ci_results_catchups set listing_failures = listing_failures + 1
		where repo = $1 and requested_at = $2
		returning listing_failures`, request.repo, request.requestedAt).Scan(&failures); err != nil {
		r.logger().Warn("dispatch delivery: CI-results catch-up did not count a failed listing", "repo", request.repo, "error", err)
		return
	}
	if failures < CIResultsCatchUpTries {
		r.logger().Warn("dispatch delivery: CI-results catch-up did not list the runs of a CI-results workflow; the next pass goes on from its last whole window",
			"repo", request.repo, "path", path, "listing_failures", failures, "error", cause)
		return
	}
	r.endCatchUp(outer, request, catchUpListingFailed, "why", "its listing failed in consecutive passes", "path", path, "listing_failures", failures, "error", cause)
}

func (r *Reconcile) readCatchUpGaps(ctx, outer context.Context, pass *catchUpPass, request *ciResultsCatchUp, project, repository, owner, name string) {
	rows, err := r.pool.Query(outer, `
		select run_id, attempt from ci_results_catchup_gaps
		where repo = $1 and requested_at = $2 and closed_at is null
		order by coalesce(run_started_at <= now() - $3::interval and run_started_at > now() - $4::interval, false) desc,
			case when run_started_at <= now() - $3::interval and run_started_at > now() - $4::interval then run_started_at end,
			tried_at nulls first, run_id`,
		request.repo, request.requestedAt, CIResultsRetention-CIResultsRetentionMargin, CIResultsRetention)
	if err != nil {
		if outer.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up read no open run of its request", "repo", request.repo, "error", err)
		}
		return
	}
	gaps, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ciResultsGap])
	if err != nil {
		if outer.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up read no open run of its request", "repo", request.repo, "error", err)
		}
		return
	}
	defer func() { request.left = len(gaps) - request.reads }()
	for _, gap := range gaps {
		if request.reads >= CIResultsCatchUpReadsPerPass || pass.spent() || ctx.Err() != nil {
			return
		}
		key := specresults.RunKey{Repository: repository, RunID: gap.RunID, Attempt: gap.Attempt}
		began := pass.requests == 0
		before, beforeErr := ciReadAnswersKept(outer, r.pool, key)
		request.reads++
		read, err := r.ciResults.Read(ctx, project, key)
		outcome := read.Outcome
		switch {
		case errors.Is(err, ErrRunNotFound):
			outcome, err = catchUpRunNotFound, nil
		case errors.Is(err, ErrAttemptNotLatest):
			outcome, err = catchUpNotLatest, nil
		}
		var kept bool
		switch {
		case err != nil:
			after, afterErr := ciReadAnswersKept(outer, r.pool, key)
			progressed := beforeErr != nil || afterErr != nil || after > before
			kept = r.catchUpReadFailed(ctx, outer, pass, request, gap, project, began, progressed, err)
		case outcome == CIRunPending:
			kept = r.pendingCatchUpGap(ctx, outer, pass, request, gap, project, owner, name, read)
		default:
			kept = r.closeCatchUpGap(outer, request, gap.RunID, outcome)
		}
		if !kept {
			return
		}
	}
}

func (r *Reconcile) catchUpReadFailed(ctx, outer context.Context, pass *catchUpPass, request *ciResultsCatchUp, gap ciResultsGap, project string, began, progressed bool, err error) bool {
	switch {
	case pass.cut(ctx):
		switch {
		case progressed:
			r.logger().Info("dispatch delivery: the pass's bounds cut short a CI-results catch-up read; the next pass goes on from the answers it kept",
				"repo", request.repo, "run_id", gap.RunID, "attempt", gap.Attempt, "error", err)
			r.progressedCatchUpGap(outer, request, gap)
		case began:
			r.logger().Warn("dispatch delivery: the pass's bounds cut short a CI-results catch-up read that had all of them and kept no new answer",
				"repo", request.repo, "run_id", gap.RunID, "attempt", gap.Attempt, "requests", CIResultsCatchUpRequestsPerPass, "error", err)
			r.catchUpGapFailed(outer, request, gap, project, err)
		default:
			r.logger().Info("dispatch delivery: the pass's bounds cut short a CI-results catch-up read before it kept an answer; the next pass reads it again",
				"repo", request.repo, "run_id", gap.RunID, "attempt", gap.Attempt, "error", err)
		}
		return false
	case outer.Err() != nil:
		return false
	case errors.Is(err, githubapp.ErrNoInstallation):
		r.endCatchUp(outer, request, catchUpNotInstalled, "why", "the App is not installed on the repository", "run_id", gap.RunID, "error", err)
		return false
	}
	githubreads.NoteFailure(ctx, err)
	if _, limited := githubapp.AsRateLimit(err); limited {
		r.logger().Warn("dispatch delivery: a GitHub rate limit ended the CI-results catch-up's reads; the next pass reads the run again",
			"repo", request.repo, "run_id", gap.RunID, "attempt", gap.Attempt, "error", err)
		return false
	}
	if progressed {
		r.logger().Warn("dispatch delivery: CI-results catch-up did not finish reading a CI-results run; a later pass goes on from the answers it kept",
			"repo", request.repo, "run_id", gap.RunID, "attempt", gap.Attempt, "project", project, "error", err)
		return r.progressedCatchUpGap(outer, request, gap)
	}
	return r.catchUpGapFailed(outer, request, gap, project, err)
}

func (r *Reconcile) pendingCatchUpGap(ctx, outer context.Context, pass *catchUpPass, request *ciResultsCatchUp, gap ciResultsGap, project, owner, name string, read CIRunRead) bool {
	if read.Status != "queued" || read.StartedAt.IsZero() || !r.clock.Now().After(read.StartedAt.Add(CIResultsQueueLimit)) {
		return r.touchCatchUpGap(outer, request, gap)
	}
	if ctx.Err() != nil {
		return false
	}
	jobs, err := ListWorkflowRunAttemptJobs(ctx, r.clock, r.github, owner, name, gap.RunID, int(gap.Attempt))
	switch {
	case errors.Is(err, ErrRunNotFound):
		return r.closeCatchUpGap(outer, request, gap.RunID, catchUpRunNotFound)
	case err != nil:
		return r.catchUpReadFailed(ctx, outer, pass, request, gap, project, false, false, err)
	case len(jobs) == 0:
		return r.giveUpCatchUpGap(outer, request, gap, catchUpAbandoned, "why", "GitHub left the run queued with no job for more than a day",
			"queued_since", read.StartedAt.UTC().Format(time.RFC3339))
	}
	return r.touchCatchUpGap(outer, request, gap)
}

func (r *Reconcile) touchCatchUpGap(ctx context.Context, request *ciResultsCatchUp, gap ciResultsGap) bool {
	if _, err := r.pool.Exec(ctx, `
		update ci_results_catchup_gaps set tried_at = now(), failures = 0
		where repo = $1 and requested_at = $2 and run_id = $3`, request.repo, request.requestedAt, gap.RunID); err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up did not stamp a run whose read is pending", "repo", request.repo, "run_id", gap.RunID, "error", err)
		}
		return false
	}
	return true
}

func (r *Reconcile) progressedCatchUpGap(ctx context.Context, request *ciResultsCatchUp, gap ciResultsGap) bool {
	if _, err := r.pool.Exec(ctx, `
		update ci_results_catchup_gaps set failures = 0
		where repo = $1 and requested_at = $2 and run_id = $3`, request.repo, request.requestedAt, gap.RunID); err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up did not note a read that kept new answers", "repo", request.repo, "run_id", gap.RunID, "error", err)
		}
		return false
	}
	return true
}

func (r *Reconcile) catchUpGapFailed(ctx context.Context, request *ciResultsCatchUp, gap ciResultsGap, project string, cause error) bool {
	var failures int
	if err := r.pool.QueryRow(ctx, `
		update ci_results_catchup_gaps set tried_at = now(), failures = failures + 1
		where repo = $1 and requested_at = $2 and run_id = $3
		returning failures`, request.repo, request.requestedAt, gap.RunID).Scan(&failures); err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up did not count a failed read", "repo", request.repo, "run_id", gap.RunID, "error", err)
		}
		return false
	}
	if failures < CIResultsCatchUpTries {
		r.logger().Warn("dispatch delivery: CI-results catch-up did not read a CI-results run and kept no new answer of it; a later pass reads it again",
			"repo", request.repo, "run_id", gap.RunID, "attempt", gap.Attempt, "project", project, "failures", failures, "error", cause)
		return true
	}
	return r.giveUpCatchUpGap(ctx, request, gap, catchUpFailed, "why", "its read made no progress in consecutive tries",
		"project", project, "failures", failures, "error", cause)
}

func (r *Reconcile) closeCatchUpGap(ctx context.Context, request *ciResultsCatchUp, runID int64, outcome string) bool {
	_, kept := r.closedCatchUpGap(ctx, request, runID, outcome)
	return kept
}

func (r *Reconcile) closedCatchUpGap(ctx context.Context, request *ciResultsCatchUp, runID int64, outcome string) (closed, kept bool) {
	var count int64
	if err := r.pool.QueryRow(ctx, `
		with closed as (
			update ci_results_catchup_gaps set tried_at = now(), closed_at = now(), outcome = $4
			where repo = $1 and requested_at = $2 and run_id = $3 and closed_at is null
			returning run_id
		)
		update ci_results_catchups set open = open - (select count(*) from closed)
		where repo = $1 and requested_at = $2
		returning open, (select count(*) from closed)`, request.repo, request.requestedAt, runID, outcome).Scan(&request.open, &count); err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up did not close a run it read; a later pass reads it again",
				"repo", request.repo, "run_id", runID, "outcome", outcome, "error", err)
		}
		return false, false
	}
	return count > 0, true
}

func (r *Reconcile) giveUpCatchUpGap(ctx context.Context, request *ciResultsCatchUp, gap ciResultsGap, reason string, fields ...any) bool {
	closed, kept := r.closedCatchUpGap(ctx, request, gap.RunID, reason)
	if closed {
		r.catchUpFailures.Inc([2]string{"reason", reason})
		r.logger().Error("dispatch delivery: CI-results catch-up gave up a run; its results are not read",
			append([]any{"repo", request.repo, "run_id", gap.RunID, "attempt", gap.Attempt, "catchup_failed", reason}, fields...)...)
	}
	return kept
}

func (r *Reconcile) endCatchUp(ctx context.Context, request *ciResultsCatchUp, reason string, fields ...any) {
	if err := r.pool.QueryRow(ctx, `
		with closed as (
			update ci_results_catchup_gaps set closed_at = now(), outcome = $3
			where repo = $1 and requested_at = $2 and closed_at is null
		)
		update ci_results_catchups set enumerated_at = coalesce(enumerated_at, now()), open = 0, ended = $3
		where repo = $1 and requested_at = $2
		returning coalesce(gaps, 0)`, request.repo, request.requestedAt, reason).Scan(&request.gaps); err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: CI-results catch-up did not end a request it cannot serve", "repo", request.repo,
				"catchup_failed", reason, "error", err)
		}
		return
	}
	request.enumerated, request.open, request.ended = true, 0, reason
	r.catchUpFailures.Inc([2]string{"reason", reason})
	r.logger().Error("dispatch delivery: CI-results catch-up gave up a request; the runs of its range it did not read are not read",
		append([]any{"repo", request.repo, "requested_at", request.requestedAt.UTC().Format(time.RFC3339Nano), "catchup_failed", reason}, fields...)...)
}

func noRunsListed(err error) bool {
	var status *githubapp.StatusError
	return errors.As(err, &status) && status.Status == http.StatusNotFound
}

func latestAttempt(run FetchedRun) int64 {
	if run.RunAttempt == nil {
		return 1
	}
	return int64(*run.RunAttempt)
}

func attemptStartedAt(run FetchedRun) *time.Time {
	for _, at := range [...]time.Time{run.StartedAt, run.CreatedAt} {
		if !at.IsZero() {
			return &at
		}
	}
	return nil
}

const owedRunAt = `coalesce(
	case when pg_input_is_valid(payload, 'jsonb') then
		case when pg_input_is_valid(payload::jsonb ->> 'run_started_at', 'timestamptz') then (payload::jsonb ->> 'run_started_at')::timestamptz
			when pg_input_is_valid(payload::jsonb ->> 'updated_at', 'timestamptz') then (payload::jsonb ->> 'updated_at')::timestamptz end
	end,
	received_at)`

func (r *Reconcile) alertCIResultsNearRetention(ctx context.Context) {
	var owed, gaps int64
	var oldest *time.Time
	if err := r.pool.QueryRow(ctx, `
		with owed as (
			select run_at from (select `+owedRunAt+` as run_at from delivery_owed_envelopes where subject like any($1::text[])) o
			where run_at <= now() - $2::interval
		), gaps as (
			select run_started_at from ci_results_catchup_gaps where closed_at is null and run_started_at <= now() - $2::interval
		)
		select (select count(*) from owed), (select count(*) from gaps),
			least((select min(run_at) from owed), (select min(run_started_at) from gaps))`,
		ciResultsOwedSubjects, CIResultsRetention-CIResultsRetentionMargin).Scan(&owed, &gaps, &oldest); err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: read no CI-results debt near its reports' retention", "error", err)
		}
		return
	}
	if owed == 0 && gaps == 0 {
		return
	}
	r.logger().Error("dispatch delivery: CI-results runs still owed are near or past their reports' retention; they are read first",
		"owed", owed, "gaps", gaps, "oldest", oldest.UTC().Format(time.RFC3339),
		"retention", CIResultsRetention.String(), "margin", CIResultsRetentionMargin.String())
}

func oweCIResultsCatchUps(ctx context.Context, db windowDB, reason string, since *time.Time, repository string, readBefore bool) (int64, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var repos []string
	var starts []time.Time
	if err := tx.QueryRow(ctx, `
		with repos as (
			select distinct lower(p.default_repo) as repo from projects p
			where coalesce(p.default_repo, '') <> '' and ($2 = '' or lower(p.default_repo) = lower($2))
				and (not $3 or exists (select from spec_check_run_reads s where s.repository = lower(p.default_repo)))
		), folded as (
			delete from ci_results_catchups c using repos
			where c.repo = repos.repo and c.reason is not null and c.enumerated_at is null and c.listing_path is null
			returning c.repo, c.since
		), starts as (
			select repos.repo, least(coalesce($1::timestamptz,
					(select s.caught_up_at from merge_window_event_stream s where s.stream = $4) - $5::interval,
					now() - $6::interval),
				min(folded.since)) as since
			from repos left join folded on folded.repo = repos.repo
			group by repos.repo
		)
		select coalesce(array_agg(repo), '{}'), coalesce(array_agg(since), '{}') from starts`,
		since, repository, readBefore, consumernames.NotificationStream, CIResultsDeliveryReach, CIResultsCatchUpRange).Scan(&repos, &starts); err != nil {
		return 0, err
	}
	var requested int64
	if len(repos) > 0 {
		tag, err := tx.Exec(ctx, `
			insert into ci_results_catchups (repo, since, until, requested_at, reason)
			select start.repo, piece, least(piece + $3::interval, now()), least(piece + $3::interval, now()), $4
			from unnest($1::text[], $2::timestamptz[]) as start(repo, since)
			cross join lateral generate_series(start.since, now(), $3::interval) as piece
			where piece < now()
			on conflict do nothing`, repos, starts, CIResultsCatchUpRange, reason)
		if err != nil {
			return 0, err
		}
		requested = tag.RowsAffected()
	}
	return requested, tx.Commit(ctx)
}
