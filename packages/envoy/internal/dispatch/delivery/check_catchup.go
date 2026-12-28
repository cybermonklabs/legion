package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// DeliveryCheckCatchup is a PR-checks catch-up request (delivery_check_catchups) as the settings
// routes answer it: when an operator requested it, the PR-checks workflow it belongs to, whether it
// rereads the runs Dispatch already holds proved (RereadProved), the listing window the insert
// pinned (ListingSince to ListingUntil), when a reconcile pass finished enumerating its gaps or why
// a pass stopped the enumeration for good (StopReason), how many gaps the enumeration found, and
// how many of them are open, in progress (open with a numbered jobs listing partway), closed,
// proved deleted and unavailable. The counts are null until the enumeration finishes. A request is
// finished once it is enumerated and open is 0, or stopped; it owes nothing only once it is
// enumerated, unstopped, and open, in_progress and unavailable are all 0.
//
// An operator requests a catch-up by inserting into delivery_check_catchups. Before rollout the
// operator records reread_from_run_id, the oldest run settled by the old proof or the release's
// first run. After the listener and Dispatch writers drain, the operator requests the reread with
// reread_proved and that same bound.
// The insert binds the request to the delivery settings then saved: their PR-checks workflow path
// and the moment they were saved. A request whose settings were saved again since is out of scope
// (ScopedTo): no pass reads it and no settings route answers it. Each write of the catch-up runs in
// a transaction that first reads the settings row `for share` and compares it with the request, so
// a save that lands while a pass reads GitHub retires the request before the pass writes anything
// more of it.
//
// The reconcile passes enumerate the newest request of the deploy repository, where the PR-checks
// workflow is not the deploy workflow. The window is the one the insert pinned
// (20261227194734): from poll_since, where the five-minute listing's window started when the
// request was made, to listing_until, the request's time rounded up to the second. For a reread
// the window starts at the earlier of poll_since and the creation of reread_from_run_id; where
// Dispatch holds no creation of that run, the first pass reads it from GitHub, and a 404 or 410
// stops the request (reread_bound_not_found). A pass that finds no pinned start stops the request
// (no_listing_bound), and so does one that finds the start after the end (inverted_range). The
// listing halves the window until each part holds at most 500 runs and its pages, estimated from
// the length of its first page, fit one pass's budget, or until the part can be halved no more; a
// part that cannot be halved and holds more runs than GitHub lists stops the request
// (window_over_result_cap), and so does one whose pages exceed one pass's budget
// (window_over_pass_budget). A part the budget cuts is recorded as pending_until and listed first
// by the next pass. Each part must hold exactly the runs GitHub counts, each once, with the same
// count on every page. After each part listed so, the pass records its runs that are gaps, each
// with the pass's time as found_at, and how far it listed: listed_through, the part's end, and
// listing_pages, the listing pages decoded for the parts recorded. A later pass lists on from
// listed_through, so a pass the budget or a failure ends keeps the parts it finished. Once the last
// part is recorded, the pass adds the stored runs created in the whole window that are gaps, of
// the request's workflow alone: a row whose workflow_path names the workflow, whatever its kind,
// and a PR-checks row that names no path (stored before Dispatch recorded paths), which the gap's
// read drops where GitHub places it under another workflow. It also carries every gap an earlier
// request of the same workflow still owes (open or unavailable in the latest earlier request that
// names the run), so a newer request never drops a run an earlier one could not read; it leaves out
// only a run whose stored row names another workflow, a path a read recorded there. A run with no
// stored row is carried: a missing row is no sign of another workflow. A run is a
// gap unless the stored row holds the listed attempt completed as a PR-checks run with a final
// jobs proof its job rows still match; a jobs-unfetchable mark hides no gap. A request with
// RereadProved skips no run on that rule: every run of the listing and every stored run of the
// window is a gap, so a proof the release before's listing wrote is read again.
//
// Each pass with the request enumerated reads its open gaps least recently tried first: those no
// pass has tried, then by last_tried_at, each group in run order. Before its first GitHub request
// for a gap, the pass commits the gap's try in a statement of its own (tries + 1, and the pass's
// time as last_tried_at), so a pass cancelled before the read keeps it and the next pass reads
// other gaps first. It reads the run by its id, never as a listing named it. A different ID or
// an attempt older than the one listed or stored leaves the gap open with a warning. For a
// completed attempt, including one newer than expected, it checks and locks the stored row if
// it exists. It skips the jobs read if that row holds a later attempt; it does not wait for a
// first insert until settlement. No lock is held during the numbered jobs read, in which a page
// holding a job of a different run or attempt is a change of the listing.
//
// The numbered jobs listing (GET .../actions/runs/{id}/attempts/{n}/jobs) is owed work that passes
// share (check_catchup_jobs.go): each page read is recorded on the gap at once (jobs_attempt,
// jobs_next_page, jobs_total, jobs_listed), so the next pass reads on from the page after it and
// reads no page twice; the gap counts in_progress meanwhile. A page that names another total_count
// than the pages before, a page holding a job of another run or attempt, or pages that end without
// holding exactly the jobs counted, each once, start the listing again from page 1 once
// (jobs_restarted); a second change leaves the gap unavailable with reason jobs_listing_changed. A
// pass that ends the listing without settling the gap drops its pages but keeps jobs_attempt and
// jobs_restarted, so a listing of the same attempt starts again only once.
//
// Where GitHub's read names another workflow, the run is no gap: the pass drops the gap where
// Dispatch stores no row of the run (writing none), a row with no path (recording GitHub's path
// there) or a row that already names GitHub's path. The gap stays open where the stored row names a
// third workflow. Before writing, it locks the run key and then the stored row, and the gap stays
// open if the stored row names another workflow path.
// The transaction decides the row's classification and its facts apart. It first classifies a row
// stored as a deploy run of the PR-checks path as a PR-checks run, changing its kind alone (and
// recording GitHub's path where the row names none). It then writes the run's facts only where
// Dispatch holds no later attempt and no later completion of the same attempt, and the jobs, also
// where Dispatch already holds that attempt completed: exactly the jobs the numbered listing named,
// dropping job rows it does not name, with their final jobs proof, or, where the listing proves an
// empty attempt, no job row and an empty proof of that attempt. A gap closes only on that write, in
// that transaction: where the row is then a PR-checks run of the attempt read, with a completion,
// and holds the final jobs proof the write took, or where GitHub's run read says the attempt
// completed and its numbered listing proves an empty attempt: one page whose jobs key lists no job,
// names a total_count of exactly 0 and carries no Link header (githubapp.ErrEmptyPageLinksNext).
// No proof that Dispatch already stores closes a gap, whichever release, listing or envelope
// wrote it.
//
// A run whose read answers 404 is proved deleted (outcome deleted) only where, in the same pass,
// the read of its repository (GET /repos/{owner}/{repo}) answers 200 naming that repository; the
// gap records both statuses (run_read_status, repository_read_status). Where that read answers
// anything else, the gap is unavailable with reason run_not_found and both reads, the repository's
// error in repository_read_error; a rate limit or the budget on it leaves the gap open.
//
// A gap GitHub cannot answer otherwise becomes unavailable, never closed, with its reason and the
// attempt that failed (failed_attempt): run_not_found where the run's read answers 410, with
// run_read_status 410; jobs_not_found where the run's read succeeds and the numbered jobs listing
// of the attempt it names answers 404 at the gap's fifth try or a later one; jobs_empty_unproved
// where that listing lists no job and proves no empty attempt (a total_count missing or other than
// 0, no jobs key, or a Link header on the empty page) at the gap's fifth try or a later one;
// jobs_listing_changed as above. Before it records a reason, the pass takes the same locks as for
// proof, even if the stored row does not exist, and keeps the gap open where Dispatch holds a later
// attempt than the one that failed. Each is recorded once, logged once at ERROR (`dispatch
// delivery: check catch-up: run unavailable`, naming failed_attempt) and counted once on
// envoy_dispatch_delivery_check_catchup_unavailable_total.
// Every other outcome keeps it open: a run
// still in progress, a run GitHub names no attempt of, a later attempt Dispatch already holds, a
// failed jobs page, a jobs write that proves nothing, a missing installation and any other
// failure. A rate limit ends the pass's reads, and so does the pass's budget of
// CheckCatchupRequestsPerPass.
//
// Each pass that finds the request in scope and unfinished then counts its gaps by outcome into
// gaps, open, in_progress, closed, deleted and unavailable, and logs one INFO line, `dispatch
// delivery: check catch-up`, with
// how far the listing got (listed_through), the counts, the GitHub requests the pass's budget let
// through (requests) and whether the budget refused one (capped). A pass that finds the request
// unenumerated and neither records a window nor finishes the enumeration adds one to
// stalled_passes, which a recorded window sets back to 0; from the fifth such pass in a row, each
// logs `dispatch delivery: check catch-up: enumeration stalled` at ERROR and counts
// envoy_dispatch_delivery_check_catchup_stalled_total. Each pass sets
// envoy_dispatch_delivery_check_catchup_oldest_open_gap_seconds to the age of the request's oldest
// open gap (its found_at), 0 with none, and while that age passes a day logs `dispatch delivery:
// check catch-up: open gap older than 24h` at ERROR.
//
// Which write wins each fact the catch-up writes, beside the intake and the five-minute listing of
// this release and the writes of the release before (UpsertRun and UpsertRunJobs state theirs):
//
//   - kind, and workflow_path where the row names none: set to pr_checks only on a row stored as a
//     deploy run that GitHub's read places under the request's PR-checks path, under the row's lock
//     and the settings fence. Both releases decide kind from the saved settings, which name that
//     path for PR checks and not for deploys while the request is in scope, so neither writes
//     deploy over it.
//   - The attempt snapshot: written through runNotOlder, as the five-minute listing writes it, so
//     no write of the catch-up lowers the row.
//   - Job rows and the final jobs proof: written as UpsertRunJobs writes a numbered listing, under
//     the row's lock, and only where the row is then a pr_checks row of the attempt read,
//     completed; job rows that listing does not name are dropped, and the proof's digest written
//     again over the rows left.
//   - delivery_check_catchups and delivery_check_catchup_gaps: the catch-up alone writes them, each
//     write under the settings fence, and a gap's outcome once, where it is null. The release before
//     never names them, and no guard of a write or of a jobs skip of delivery_runs or
//     delivery_run_jobs reads them, so a stale value there only adds or orders a read.
//
// The catch-up writes no jobs-unfetchable mark.
type DeliveryCheckCatchup struct {
	RequestedAt  time.Time  `json:"requested_at"`
	WorkflowPath *string    `json:"workflow_path"`
	RereadProved bool       `json:"reread_proved"`
	ListingSince *time.Time `json:"listing_since"`
	ListingUntil *time.Time `json:"listing_until"`
	EnumeratedAt *time.Time `json:"enumerated_at"`
	StopReason   *string    `json:"stop_reason"`
	Gaps         *int       `json:"gaps"`
	Open         *int       `json:"open"`
	InProgress   *int       `json:"in_progress"`
	Closed       *int       `json:"closed"`
	Deleted      *int       `json:"deleted"`
	Unavailable  *int       `json:"unavailable"`

	repo                        string
	settingsSavedAt             *time.Time
	rereadFromRunID             *int64
	pollSince                   *time.Time
	listedThrough, pendingUntil *time.Time
}

// NewestCheckCatchup answers the newest PR-checks catch-up request of repo, its name matched
// without regard to case, whatever settings it belongs to, or nil where there is none.
func NewestCheckCatchup(ctx context.Context, q store.Queryer, repo string) (*DeliveryCheckCatchup, error) {
	var request DeliveryCheckCatchup
	err := q.QueryRow(ctx, `
		select repo, requested_at, workflow_path, reread_proved, settings_saved_at, reread_from_run_id, poll_since, listing_since,
			listing_until, listed_through, pending_until, enumerated_at, stop_reason, gaps, open, in_progress, closed, deleted, unavailable
		from delivery_check_catchups where lower(repo) = lower($1) order by requested_at desc, repo limit 1`, repo).
		Scan(&request.repo, &request.RequestedAt, &request.WorkflowPath, &request.RereadProved, &request.settingsSavedAt,
			&request.rereadFromRunID, &request.pollSince, &request.ListingSince, &request.ListingUntil, &request.listedThrough,
			&request.pendingUntil, &request.EnumeratedAt, &request.StopReason, &request.Gaps, &request.Open, &request.InProgress,
			&request.Closed, &request.Deleted, &request.Unavailable)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the PR-checks catch-up request of %s: %w", repo, err)
	}
	return &request, nil
}

// ScopedTo answers the request where it belongs to settings: it was made while the settings saved
// at settings.UpdatedAt held, and it names their PR-checks workflow path. It answers nil for a nil
// request and for one of other settings.
func (request *DeliveryCheckCatchup) ScopedTo(settings DeliverySettings) *DeliveryCheckCatchup {
	if request == nil || !request.scopeIs(settings.PRChecksWorkflowPath, settings.UpdatedAt) {
		return nil
	}
	return request
}

func (request *DeliveryCheckCatchup) scopeIs(workflowPath string, savedAt time.Time) bool {
	return request.WorkflowPath != nil && *request.WorkflowPath == workflowPath &&
		request.settingsSavedAt != nil && request.settingsSavedAt.Equal(savedAt)
}

func (request *DeliveryCheckCatchup) finished() bool {
	return request.StopReason != nil || request.EnumeratedAt != nil && request.Open != nil && *request.Open == 0
}

// CheckCatchupRequestsPerPass is the budget of GitHub requests one reconcile pass spends on a
// PR-checks catch-up (githubreads.WithBudget, around the whole catch-up): the GitHub client spends
// one on each request it sends under it, a cold token's installation lookup and mint, each listing
// page, run read and jobs page, each retry and each redirect hop included, and refuses each request
// past it, which ends the pass's reads (capped). So the worst pass sends exactly this many. A pass
// runs once a ReconcileInterval and a restart runs one at once, so an hour sends at most 1,200
// requests, or 1,300 with a restart's extra pass, about a quarter of the 5,000 an hour that GitHub
// gives an App installation at the least; the five-minute listing, the intakes and the pass's other
// steps spend from the same installation budget. A listing window of at most 500 runs takes at most
// 50 pages of 10; one whose first page is so short that its pages would outrun the budget is halved
// again. From the ordinary BackfillWindow bound, at most 21 first pages reach a window of at most
// 500 runs, so a pass with a cold token and no retry or redirect records at least one window,
// unless GitHub counts over 500 runs created within two seconds: such a part, which cannot be
// halved, is listed whole in up to 98 pages, by the next pass where the budget cuts it
// (pending_until), and one of more pages stops the request. A gap costs one run read
// and, once its run completed, one jobs page per 40 jobs: a pass reads 100 gaps of runs in
// progress, or 50 of completed runs with up to 40 jobs, a token's requests fewer. The next pass
// lists on from the last window recorded, and the gaps left unread stay open, read before the gaps
// this pass tried.
const CheckCatchupRequestsPerPass = 100

const (
	checkCatchupGapTries      = 5
	checkCatchupStalledPasses = 5
	checkCatchupGapAgeAlert   = 24 * time.Hour
	checkCatchupRecordTimeout = 10 * time.Second
)

const (
	checkGapRunNotFound        = "run_not_found"
	checkGapJobsNotFound       = "jobs_not_found"
	checkGapJobsEmptyUnproved  = "jobs_empty_unproved"
	checkGapJobsListingChanged = "jobs_listing_changed"
	checkCatchupEnumeration    = "enumeration"
)

const (
	checkStopInvertedRange        = "inverted_range"
	checkStopNoListingBound       = "no_listing_bound"
	checkStopRereadBoundNotFound  = "reread_bound_not_found"
	checkStopWindowOverResultCap  = "window_over_result_cap"
	checkStopWindowOverPassBudget = "window_over_pass_budget"
)

// CheckCatchupMetrics holds the PR-checks catch-up's series (NewCheckCatchupMetrics), which a
// Reconcile given them writes (Reconcile.WithCheckCatchupMetrics).
type CheckCatchupMetrics struct {
	unavailable, stalled *metrics.FixedCounter
	oldestOpenGap        *metrics.FloatGauge
}

// NewCheckCatchupMetrics registers on registry the PR-checks catch-up's series. None names a
// repository: the process serves its registry to callers with no Dispatch identity, so the
// repository stays in the log lines. envoy_dispatch_delivery_check_catchup_unavailable_total{reason}
// counts each gap a pass recorded as unavailable, once, by reason (run_not_found, jobs_not_found,
// jobs_empty_unproved, jobs_listing_changed). envoy_dispatch_delivery_check_catchup_stalled_total{stage} counts each pass,
// from the fifth in a row, whose listing of an unenumerated request neither recorded a window nor
// finished the enumeration (stage enumeration).
// envoy_dispatch_delivery_check_catchup_oldest_open_gap_seconds reads, as of the last pass, the age
// of the oldest open gap of the request in scope, 0 with none. A process creates them once and
// gives them to its Reconcile.
func NewCheckCatchupMetrics(registry *metrics.Registry) *CheckCatchupMetrics {
	return &CheckCatchupMetrics{
		unavailable: registry.NewFixedCounter("envoy_dispatch_delivery_check_catchup_unavailable_total",
			"PR-checks catch-up gaps a reconcile pass recorded as unavailable, each once, by reason: run_not_found (the run's read answered 410, or 404 while the read of its repository in the same pass did not answer 200), jobs_not_found (the numbered jobs listing of the attempt the run's read named answered 404 at the gap's fifth try or later), jobs_empty_unproved (that listing listed no job and proved no empty attempt, a total_count of exactly 0 and no Link header, at the gap's fifth try or later), jobs_listing_changed (that listing changed while it was read, again after its one restart from page 1). Dispatch records an unavailable gap only when it holds no later attempt. Each also logs \"dispatch delivery: check catch-up: run unavailable\" at ERROR with repo, requested_at, run_id, failed_attempt and reason",
			metrics.Label{Name: "reason", Values: []string{checkGapRunNotFound, checkGapJobsNotFound, checkGapJobsEmptyUnproved, checkGapJobsListingChanged}}),
		stalled: registry.NewFixedCounter("envoy_dispatch_delivery_check_catchup_stalled_total",
			"Reconcile passes, from the fifth in a row, whose listing of an unenumerated PR-checks catch-up request neither recorded a window nor finished the enumeration (stage enumeration); each also logs \"dispatch delivery: check catch-up: enumeration stalled\" at ERROR",
			metrics.Label{Name: "stage", Values: []string{checkCatchupEnumeration}}),
		oldestOpenGap: registry.NewFloatGauge("envoy_dispatch_delivery_check_catchup_oldest_open_gap_seconds",
			"The age, as of the last reconcile pass, of the oldest open gap of the PR-checks catch-up request in scope, from when a pass first recorded it, 0 with none; a pass that finds it past a day logs \"dispatch delivery: check catch-up: open gap older than 24h\" at ERROR"),
	}
}

// WithCheckCatchupMetrics gives the reconcile the process's PR-checks catch-up series
// (NewCheckCatchupMetrics). Without them a pass still logs each ERROR line and writes no series.
func (r *Reconcile) WithCheckCatchupMetrics(series *CheckCatchupMetrics) *Reconcile {
	r.checkCatchup = series
	return r
}

func (series *CheckCatchupMetrics) countUnavailable(reason string) {
	if series != nil {
		series.unavailable.Inc(reason)
	}
}

func (series *CheckCatchupMetrics) countStalled() {
	if series != nil {
		series.stalled.Inc(checkCatchupEnumeration)
	}
}

func (series *CheckCatchupMetrics) setOldestOpenGap(age time.Duration) {
	if series != nil {
		series.oldestOpenGap.Set(age.Seconds())
	}
}

type checkGap struct {
	runID   int64
	attempt *int
}

var (
	errCheckAttemptUnknown     = errors.New("GitHub names no attempt of the run, so no numbered jobs listing can prove it")
	errCheckCatchupRetired     = errors.New("the delivery settings were saved since the request, which retires it")
	errCheckCatchupStopped     = errors.New("the pass stopped the request's enumeration for good")
	errCheckRunOfOtherWorkflow = errors.New("the run belongs to a workflow other than the catch-up's PR-checks workflow, so the catch-up writes nothing of it")
)

func (r *Reconcile) catchUpChecks(ctx context.Context, owner, repo string, settings DeliverySettings, now time.Time) {
	repoFull := settings.DeployRepo
	if sameWorkflow(settings.PRChecksWorkflowPath, settings.DeployWorkflowPath) {
		r.checkCatchup.setOldestOpenGap(0)
		return
	}
	newest, err := NewestCheckCatchup(ctx, r.pool, repoFull)
	if err != nil {
		r.logger().Warn("dispatch delivery: check catch-up: read the request", "repo", repoFull, "error", err)
		return
	}
	request := newest.ScopedTo(settings)
	if request == nil || request.finished() {
		r.checkCatchup.setOldestOpenGap(0)
		return
	}
	ctx = githubreads.WithBudget(ctx, CheckCatchupRequestsPerPass)
	enumerating, listedBefore := request.EnumeratedAt == nil, request.listedThrough
	var capped bool
	if enumerating {
		err = r.enumerateCheckGaps(ctx, owner, repo, settings, request, now)
		capped = errors.Is(err, githubreads.ErrBudgetSpent)
	}
	if err == nil && request.EnumeratedAt != nil {
		capped, err = r.readCheckGaps(ctx, owner, repo, settings, request, now)
	}
	switch {
	case errors.Is(err, errCheckCatchupRetired), errors.Is(err, errCheckCatchupStopped):
	case capped:
	case err != nil && request.EnumeratedAt == nil:
		r.logger().Warn("dispatch delivery: check catch-up: enumerate the gaps; the next pass lists on from the last window recorded",
			"repo", repoFull, "requested_at", request.RequestedAt, "listed_through", logged(request.listedThrough), "error", githubapp.ShownErr(err))
	case err != nil:
		r.logger().Warn("dispatch delivery: check catch-up: read the open gaps", "repo", repoFull, "requested_at", request.RequestedAt, "error", err)
	}
	if !errors.Is(err, errCheckCatchupRetired) {
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkCatchupRecordTimeout)
		stalled := enumerating && request.EnumeratedAt == nil && request.StopReason == nil && !listedPast(request.listedThrough, listedBefore)
		err = r.recordCheckCatchupPass(record, request, repoFull, stalled, now)
		cancel()
		if err != nil && !errors.Is(err, errCheckCatchupRetired) {
			r.logger().Warn("dispatch delivery: check catch-up: record the pass's counts", "repo", repoFull, "requested_at", request.RequestedAt, "error", err)
		}
	}
	if errors.Is(err, errCheckCatchupRetired) {
		r.checkCatchup.setOldestOpenGap(0)
		r.logger().Warn("dispatch delivery: check catch-up: the delivery settings were saved during the pass; the request is retired and nothing more of it is written",
			"repo", repoFull, "requested_at", request.RequestedAt)
	}
	r.logger().Info("dispatch delivery: check catch-up", "repo", repoFull, "requested_at", request.RequestedAt,
		"workflow_path", settings.PRChecksWorkflowPath, "reread_proved", request.RereadProved, "listed_through", logged(request.listedThrough),
		"enumerated", request.EnumeratedAt != nil, "stop_reason", logged(request.StopReason), "gaps", logged(request.Gaps), "open", logged(request.Open),
		"in_progress", logged(request.InProgress), "closed", logged(request.Closed), "deleted", logged(request.Deleted),
		"unavailable", logged(request.Unavailable), "requests", githubreads.Spent(ctx), "capped", capped)
}

func listedPast(through, before *time.Time) bool {
	return through != nil && (before == nil || through.After(*before))
}

func logged[T any](value *T) any {
	if value == nil {
		return nil
	}
	return *value
}

func (r *Reconcile) recordCheckCatchupPass(ctx context.Context, request *DeliveryCheckCatchup, repoFull string, stalled bool, now time.Time) error {
	if request.EnumeratedAt != nil {
		if err := r.countCheckGaps(ctx, request); err != nil {
			return err
		}
	}
	if stalled {
		var passes int
		err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				update delivery_check_catchups set stalled_passes = stalled_passes + 1
				where repo = $1 and requested_at = $2 and enumerated_at is null
				returning stalled_passes`, request.repo, request.RequestedAt).Scan(&passes)
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return fmt.Errorf("record a pass whose listing did not advance: %w", err)
		case passes >= checkCatchupStalledPasses:
			r.logger().Error("dispatch delivery: check catch-up: enumeration stalled", "repo", repoFull, "requested_at", request.RequestedAt,
				"listed_through", logged(request.listedThrough), "stalled_passes", passes)
			r.checkCatchup.countStalled()
		}
	}
	var runID int64
	var attempt *int
	var foundAt time.Time
	err := r.pool.QueryRow(ctx, `
		select run_id, attempt, found_at from delivery_check_catchup_gaps
		where repo = $1 and requested_at = $2 and outcome is null order by found_at, run_id limit 1`,
		request.repo, request.RequestedAt).Scan(&runID, &attempt, &foundAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		r.checkCatchup.setOldestOpenGap(0)
		return nil
	case err != nil:
		return fmt.Errorf("read the oldest open gap: %w", err)
	}
	age := max(now.Sub(foundAt), 0)
	r.checkCatchup.setOldestOpenGap(age)
	if age > checkCatchupGapAgeAlert {
		r.logger().Error("dispatch delivery: check catch-up: open gap older than 24h", "repo", repoFull, "requested_at", request.RequestedAt,
			"run_id", runID, "attempt", logged(attempt), "age_seconds", int64(age.Seconds()))
	}
	return nil
}

func (r *Reconcile) countCheckGaps(ctx context.Context, request *DeliveryCheckCatchup) error {
	var gaps, open, inProgress, closed, deleted, unavailable int
	if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			update delivery_check_catchups c
			set gaps = counted.gaps, open = counted.open, in_progress = counted.in_progress, closed = counted.closed,
				deleted = counted.deleted, unavailable = counted.unavailable
			from (
				select count(*)::integer as gaps,
					count(*) filter (where g.outcome is null)::integer as open,
					count(*) filter (where g.outcome is null and g.jobs_next_page is not null)::integer as in_progress,
					count(*) filter (where g.outcome = 'closed')::integer as closed,
					count(*) filter (where g.outcome = 'deleted')::integer as deleted,
					count(*) filter (where g.outcome = 'unavailable')::integer as unavailable
				from delivery_check_catchup_gaps g where g.repo = $1 and g.requested_at = $2
			) as counted
			where c.repo = $1 and c.requested_at = $2
			returning c.gaps, c.open, c.in_progress, c.closed, c.deleted, c.unavailable`, request.repo, request.RequestedAt).
			Scan(&gaps, &open, &inProgress, &closed, &deleted, &unavailable)
	}); err != nil {
		return fmt.Errorf("count the gaps by outcome: %w", err)
	}
	request.Gaps, request.Open, request.InProgress, request.Closed, request.Deleted, request.Unavailable =
		&gaps, &open, &inProgress, &closed, &deleted, &unavailable
	return nil
}

func (r *Reconcile) stopCheckCatchup(ctx context.Context, request *DeliveryCheckCatchup, reason string, args ...any) error {
	err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			update delivery_check_catchups set stop_reason = $3
			where repo = $1 and requested_at = $2 and enumerated_at is null and stop_reason is null`,
			request.repo, request.RequestedAt, reason)
		return err
	})
	if err != nil {
		return fmt.Errorf("record the stop of the enumeration (%s): %w", reason, err)
	}
	request.StopReason = &reason
	r.logger().Error("dispatch delivery: check catch-up: enumeration stopped",
		append([]any{"repo", request.repo, "requested_at", request.RequestedAt, "stop_reason", reason}, args...)...)
	return errCheckCatchupStopped
}

func (r *Reconcile) fencedCheckWrite(ctx context.Context, request *DeliveryCheckCatchup, write func(tx pgx.Tx) error) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var workflowPath string
	var savedAt time.Time
	err = tx.QueryRow(ctx, `select pr_checks_workflow_path, updated_at from delivery_settings where singleton for share`).Scan(&workflowPath, &savedAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return errCheckCatchupRetired
	case err != nil:
		return fmt.Errorf("read the delivery settings: %w", err)
	case !request.scopeIs(workflowPath, savedAt):
		return errCheckCatchupRetired
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const clearCheckJobsListing = `jobs_attempt = null, jobs_next_page = null, jobs_total = null, jobs_restarted = null, jobs_listed = null`

func closeCheckGap(ctx context.Context, tx pgx.Tx, request *DeliveryCheckCatchup, runID int64) error {
	if _, err := tx.Exec(ctx, `
		update delivery_check_catchup_gaps set outcome = 'closed', `+clearCheckJobsListing+`
		where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null`,
		request.repo, request.RequestedAt, runID); err != nil {
		return fmt.Errorf("close the gap of run %d: %w", runID, err)
	}
	return nil
}

func recordCheckGaps(ctx context.Context, tx pgx.Tx, request *DeliveryCheckCatchup, runs []FetchedRun, now time.Time) error {
	if len(runs) == 0 {
		return nil
	}
	ids := make([]int64, len(runs))
	attempts := make([]*int, len(runs))
	for i, run := range runs {
		ids[i], attempts[i] = run.RunID, run.RunAttempt
	}
	if _, err := tx.Exec(ctx, `
		insert into delivery_check_catchup_gaps as g (repo, requested_at, run_id, attempt, found_at)
		select $1::text, $2::timestamptz, gap.run_id, gap.attempt, $5::timestamptz
		from unnest($3::bigint[], $4::integer[]) as gap (run_id, attempt)
		on conflict (repo, requested_at, run_id) do update set attempt = greatest(g.attempt, excluded.attempt)`,
		request.repo, request.RequestedAt, ids, attempts, now); err != nil {
		return fmt.Errorf("record the gaps: %w", err)
	}
	return nil
}

func (r *Reconcile) enumerateCheckGaps(ctx context.Context, owner, repo string, settings DeliverySettings, request *DeliveryCheckCatchup, now time.Time) error {
	repoFull, workflowPath := settings.DeployRepo, settings.PRChecksWorkflowPath
	if request.ListingSince == nil && request.RereadProved && request.pollSince != nil {
		since, err := r.checkRereadSince(ctx, owner, repo, repoFull, request)
		if errors.Is(err, errCheckRereadBoundNotFound) {
			return r.stopCheckCatchup(ctx, request, checkStopRereadBoundNotFound,
				"reread_from_run_id", logged(request.rereadFromRunID), "error", githubapp.ShownErr(err))
		}
		if err != nil {
			return err
		}
		since = minTime(since, *request.pollSince)
		if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				update delivery_check_catchups set listing_since = coalesce(listing_since, $3)
				where repo = $1 and requested_at = $2 and enumerated_at is null
				returning listing_since`, request.repo, request.RequestedAt, since).Scan(&since)
		}); err != nil {
			return fmt.Errorf("record the start of the listing: %w", err)
		}
		request.ListingSince = &since
	}
	if request.ListingSince == nil || request.ListingUntil == nil {
		return r.stopCheckCatchup(ctx, request, checkStopNoListingBound)
	}
	since, until := *request.ListingSince, *request.ListingUntil
	if since.After(until) {
		return r.stopCheckCatchup(ctx, request, checkStopInvertedRange, "listing_since", since, "listing_until", until)
	}
	if request.listedThrough == nil || request.listedThrough.Before(until) {
		err := r.listCheckRuns(ctx, owner, repo, settings, request, since, until, now)
		switch {
		case errors.Is(err, errCheckWindowOverResultCap):
			return r.stopCheckCatchup(ctx, request, checkStopWindowOverResultCap, "error", githubapp.ShownErr(err))
		case errors.Is(err, errCheckWindowOverPassBudget):
			return r.stopCheckCatchup(ctx, request, checkStopWindowOverPassBudget, "error", githubapp.ShownErr(err))
		case err != nil:
			return err
		}
	}
	stored, err := storedCheckRuns(ctx, r.pool, repoFull, workflowPath, since, until)
	if err != nil {
		return fmt.Errorf("list the stored PR-checks runs created in the listing's window: %w", err)
	}
	storedGaps, err := checkGapsOf(ctx, r.pool, repoFull, stored, request.RereadProved)
	if err != nil {
		return fmt.Errorf("compare the stored PR-checks runs with the listing's rule: %w", err)
	}
	var count int
	err = r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		if err := recordCheckGaps(ctx, tx, request, storedGaps, now); err != nil {
			return err
		}
		// A run whose stored row names another workflow is owed by no PR-checks request: a read
		// recorded GitHub's path there. A run with no stored row, or one stored with no path, is still
		// carried: a missing row is no sign of another workflow.
		if _, err := tx.Exec(ctx, `
			insert into delivery_check_catchup_gaps as g (repo, requested_at, run_id, attempt, found_at)
			select $1::text, $2::timestamptz, owed.run_id, owed.attempt, $3::timestamptz
			from (
				select distinct on (earlier.run_id) earlier.run_id, earlier.attempt, earlier.outcome
				from delivery_check_catchup_gaps earlier
				join delivery_check_catchups c on c.repo = earlier.repo and c.requested_at = earlier.requested_at
				where earlier.repo = $1 and earlier.requested_at < $2 and c.workflow_path = $4
				order by earlier.run_id, earlier.requested_at desc
			) as owed
			where (owed.outcome is null or owed.outcome = 'unavailable')
				and not exists (
					select from delivery_runs r
					where r.repo = $5 and r.run_id = owed.run_id and r.workflow_path is not null
						and not `+workflowPathIsSQL("r.workflow_path", "$4")+`)
			on conflict (repo, requested_at, run_id) do update set attempt = greatest(g.attempt, excluded.attempt)`,
			request.repo, request.RequestedAt, now, workflowPath, repoFull); err != nil {
			return fmt.Errorf("carry the gaps earlier requests still owe: %w", err)
		}
		err := tx.QueryRow(ctx, `
			with owed as (select count(*)::integer as gaps from delivery_check_catchup_gaps where repo = $1 and requested_at = $2)
			update delivery_check_catchups c
			set enumerated_at = $3, pending_until = null, gaps = owed.gaps, open = owed.gaps, in_progress = 0, closed = 0, deleted = 0,
				unavailable = 0, stalled_passes = 0
			from owed where c.repo = $1 and c.requested_at = $2 and c.enumerated_at is null
			returning c.gaps`, request.repo, request.RequestedAt, now).Scan(&count)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("record the enumeration: the request of %s at %s is gone or already enumerated", request.repo, formatWindowBound(request.RequestedAt))
		}
		if err != nil {
			return fmt.Errorf("record the enumeration: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	open, none := count, 0
	request.EnumeratedAt, request.Gaps, request.Open = &now, &count, &open
	request.InProgress, request.Closed, request.Deleted, request.Unavailable = &none, &none, &none, &none
	return nil
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

var errCheckRereadBoundNotFound = errors.New("GitHub answers 404 or 410 to the read of the reread's bound run, whose creation Dispatch does not hold")

func (r *Reconcile) checkRereadSince(ctx context.Context, owner, repo, repoFull string, request *DeliveryCheckCatchup) (time.Time, error) {
	if request.rereadFromRunID == nil {
		return time.Time{}, errors.New("the reread has no reread_from_run_id")
	}
	var created time.Time
	runID := *request.rereadFromRunID
	err := r.pool.QueryRow(ctx, `select created_at from delivery_runs where repo = $1 and run_id = $2 and created_at is not null`,
		repoFull, runID).Scan(&created)
	if errors.Is(err, pgx.ErrNoRows) {
		run, readErr := FetchWorkflowRun(ctx, r.clock, r.github, owner, repo, runID)
		if errors.Is(readErr, ErrRunNotFound) || errors.Is(readErr, errRunGone) {
			return time.Time{}, fmt.Errorf("read the reread bound, run %d: %w: %w", runID, errCheckRereadBoundNotFound, readErr)
		}
		if readErr != nil {
			return time.Time{}, fmt.Errorf("read the reread bound, run %d: %w", runID, readErr)
		}
		created = run.CreatedAt
	} else if err != nil {
		return time.Time{}, fmt.Errorf("read the creation time of the reread bound, run %d: %w", runID, err)
	}
	if created.IsZero() {
		return time.Time{}, fmt.Errorf("reread bound run %d has no creation time", runID)
	}
	return created.Truncate(time.Second), nil
}

// checkCatchupWindowRuns bounds the runs of a listing window the catch-up lists whole where the
// window can still be halved, and checkCatchupWindowPages the pages of a window it lists whole: a
// window over that cannot be listed within one pass's budget of CheckCatchupRequestsPerPass, with
// its token's lookup and mint. A window whose first page shows more pages than that is halved where
// it can be, and stops the request (window_over_pass_budget) where it cannot.
const (
	checkCatchupWindowRuns  = 500
	checkCatchupWindowPages = CheckCatchupRequestsPerPass - 2
)

var (
	errCheckWindowOverResultCap  = errors.New("a window that cannot be halved holds more runs than GitHub lists")
	errCheckWindowOverPassBudget = errors.New("a window that cannot be halved takes more listing pages than one pass's budget")
	// errCheckWindowHalve ends the listing of a window that can be halved after its first page,
	// whose pages would outrun one pass's budget: the walk lists its halves instead.
	errCheckWindowHalve = errors.New("a window that can be halved takes more listing pages than one pass's budget")
)

type checkListing struct {
	r                 *Reconcile
	owner, repo, path string
	scope             string
	retry             githubapp.PageRetry
	pages             int
	parent            func(runs []FetchedRun) error
	leaf              func(until time.Time, runs []FetchedRun, pages int) error
	begun             func(until time.Time) error
}

func (r *Reconcile) listCheckRuns(ctx context.Context, owner, repo string, settings DeliverySettings, request *DeliveryCheckCatchup, since, until, now time.Time) error {
	repoFull := settings.DeployRepo
	gapsOf := func(tx pgx.Tx, runs []FetchedRun) error {
		owed, err := checkGapsOf(ctx, r.pool, repoFull, runs, request.RereadProved)
		if err != nil {
			return fmt.Errorf("compare the listed PR-checks runs with the stored ones: %w", err)
		}
		return recordCheckGaps(ctx, tx, request, owed, now)
	}
	listing := &checkListing{
		r: r, owner: owner, repo: repo, path: settings.PRChecksWorkflowPath, retry: pageRetry(r.clock),
		scope: fmt.Sprintf("%s workflow runs for %s/%s", settings.PRChecksWorkflowPath, owner, repo),
		parent: func(runs []FetchedRun) error {
			return r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error { return gapsOf(tx, runs) })
		},
		begun: func(windowUntil time.Time) error {
			if request.pendingUntil != nil && request.pendingUntil.Equal(windowUntil) {
				return nil
			}
			if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update delivery_check_catchups set pending_until = $3 where repo = $1 and requested_at = $2 and enumerated_at is null`,
					request.repo, request.RequestedAt, windowUntil)
				return err
			}); err != nil {
				return fmt.Errorf("record the window the budget cut: %w", err)
			}
			request.pendingUntil = &windowUntil
			return nil
		},
		leaf: func(windowUntil time.Time, runs []FetchedRun, pages int) error {
			if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
				if err := gapsOf(tx, runs); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `
					update delivery_check_catchups
					set listed_through = $3, listing_pages = listing_pages + $4::integer, stalled_passes = 0,
						pending_until = case when pending_until <= $3 then null else pending_until end
					where repo = $1 and requested_at = $2 and enumerated_at is null and (listed_through is null or listed_through < $3)`,
					request.repo, request.RequestedAt, windowUntil, pages)
				if err != nil {
					return fmt.Errorf("record how far the listing got: %w", err)
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("record how far the listing got: the request of %s at %s is gone, enumerated, or listed through %s already",
						request.repo, formatWindowBound(request.RequestedAt), formatWindowBound(windowUntil))
				}
				return nil
			}); err != nil {
				return err
			}
			request.listedThrough = &windowUntil
			if request.pendingUntil != nil && !request.pendingUntil.After(windowUntil) {
				request.pendingUntil = nil
			}
			return nil
		},
	}
	start := since
	if request.listedThrough != nil {
		start = *request.listedThrough
	}
	if pending := request.pendingUntil; pending != nil && pending.Before(start) && pending.Before(until) {
		if err := listing.walk(ctx, start, *pending); err != nil {
			return err
		}
		start = *pending
	}
	return listing.walk(ctx, start, until)
}

func (l *checkListing) walk(ctx context.Context, since, until time.Time) error {
	halvable := canHalveWindow(since, until)
	splitAt := githubResultCap
	if halvable {
		splitAt = checkCatchupWindowRuns
	}
	var runs []FetchedRun
	firstTotal, decoded := -1, 0
	total, err := l.r.github.ListWorkflowRunsWhole(ctx, l.owner, l.repo, l.path, since, until, splitAt, l.retry, func(body []byte) (int, int, error) {
		var payload struct {
			TotalCount   *int               `json:"total_count"`
			WorkflowRuns *[]workflowRunItem `json:"workflow_runs"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return 0, 0, err
		}
		if payload.TotalCount == nil || payload.WorkflowRuns == nil {
			return 0, 0, errors.New("GitHub's page names no total_count or no workflow_runs")
		}
		l.pages++
		decoded++
		count, pageRuns := *payload.TotalCount, *payload.WorkflowRuns
		if firstTotal >= 0 && count != firstTotal {
			return 0, 0, fmt.Errorf("GitHub counts %d runs on this page and %d on the first", count, firstTotal)
		}
		if firstTotal < 0 {
			firstTotal = count
			perPage := len(pageRuns)
			overBudget := count <= splitAt && perPage > 0 && (count+perPage-1)/perPage > checkCatchupWindowPages
			switch {
			case !halvable && count > githubResultCap:
				return 0, 0, fmt.Errorf("%d runs in [%s, %s]: %w", count, formatWindowBound(since), formatWindowBound(until), errCheckWindowOverResultCap)
			case overBudget && halvable:
				for _, item := range pageRuns {
					runs = append(runs, fetchedRunFromItem(item))
				}
				return 0, 0, fmt.Errorf("%d runs in [%s, %s] at %d a page: %w", count, formatWindowBound(since), formatWindowBound(until), perPage, errCheckWindowHalve)
			case overBudget:
				return 0, 0, fmt.Errorf("%d runs in [%s, %s] at %d a page: %w", count, formatWindowBound(since), formatWindowBound(until), perPage, errCheckWindowOverPassBudget)
			}
		}
		for _, item := range pageRuns {
			runs = append(runs, fetchedRunFromItem(item))
		}
		return len(pageRuns), count, nil
	})
	halve := errors.Is(err, errCheckWindowHalve)
	if err != nil && !halve {
		if decoded > 0 && firstTotal <= splitAt && errors.Is(err, githubreads.ErrBudgetSpent) {
			if begunErr := l.begun(until); begunErr != nil {
				err = errors.Join(err, begunErr)
			}
		}
		return fmt.Errorf("%s in [%s, %s]: %w", l.scope, formatWindowBound(since), formatWindowBound(until), err)
	}
	if halve || total > splitAt {
		if err := l.parent(runs); err != nil {
			return err
		}
		mid := since.Add(until.Sub(since) / 2).Truncate(time.Second)
		if err := l.walk(ctx, since, mid); err != nil {
			return err
		}
		return l.walk(ctx, mid, until)
	}
	seen := make(map[int64]bool, len(runs))
	for _, run := range runs {
		if seen[run.RunID] {
			return fmt.Errorf("%s: GitHub listed run %d twice in the window [%s, %s]", l.scope, run.RunID, formatWindowBound(since), formatWindowBound(until))
		}
		seen[run.RunID] = true
	}
	if len(runs) != total {
		return fmt.Errorf("%s: GitHub's listing of the window [%s, %s] holds %d runs of the %d it counts",
			l.scope, formatWindowBound(since), formatWindowBound(until), len(runs), total)
	}
	if err := l.leaf(until, runs, l.pages); err != nil {
		return err
	}
	l.pages = 0
	return nil
}

// workflowPathIsSQL is workflowPathIs as an SQL condition on the expressions path and setting: path
// is setting, or setting names a bare file and path is that file under .github/workflows/.
func workflowPathIsSQL(path, setting string) string {
	return "(" + path + " = " + setting + " or (strpos(" + setting + ", '/') = 0 and " + path + " = ('.github/workflows/' || " + setting + ")))"
}

func storedCheckRuns(ctx context.Context, q store.Queryer, repo, workflowPath string, since, until time.Time) ([]FetchedRun, error) {
	rows, err := q.Query(ctx, `
		select r.run_id, r.run_attempt, r.completed_at, r.workflow_path from delivery_runs r
		where r.repo = $1 and (r.kind = 'pr_checks' or r.workflow_path is not null) and `+runCreatedAt+` between $2 and $3
		order by r.run_id`, repo, since, until)
	if err != nil {
		return nil, err
	}
	type storedRun struct {
		run  FetchedRun
		path *string
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRun, error) {
		var stored storedRun
		return stored, row.Scan(&stored.run.RunID, &stored.run.RunAttempt, &stored.run.CompletedAt, &stored.path)
	})
	if err != nil {
		return nil, err
	}
	owed := make([]FetchedRun, 0, len(runs))
	for _, stored := range runs {
		if stored.path == nil || workflowPathIs(*stored.path, workflowPath) {
			owed = append(owed, stored.run)
		}
	}
	return owed, nil
}

func lockCheckRunKey(ctx context.Context, tx pgx.Tx, repo string, runID int64) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(delivery_check_run_lock_key($1, $2))`, repo, runID)
}

func lockCheckRunForSettlement(ctx context.Context, tx pgx.Tx, repo string, runID int64, workflowPath string, attempt *int) (bool, error) {
	if err := lockCheckRunKey(ctx, tx, repo, runID); err != nil {
		return false, fmt.Errorf("lock run %d against insertion: %w", runID, err)
	}
	return lockStoredCheckRun(ctx, tx, repo, runID, workflowPath, attempt)
}

func lockStoredCheckRun(ctx context.Context, tx pgx.Tx, repo string, runID int64, workflowPath string, attempt *int) (later bool, err error) {
	var path *string
	err = tx.QueryRow(ctx, `select workflow_path, coalesce(run_attempt, 0) > coalesce($3::integer, 0) from delivery_runs where repo = $1 and run_id = $2 for no key update`,
		repo, runID, attempt).Scan(&path, &later)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the stored run %d: %w", runID, err)
	case path != nil && !workflowPathIs(*path, workflowPath):
		return false, fmt.Errorf("run %d is stored as a run of %s: %w", runID, *path, errCheckRunOfOtherWorkflow)
	}
	return later, nil
}

func classifyCheckRun(ctx context.Context, tx pgx.Tx, repo string, runID int64, workflowPath string) error {
	if _, err := tx.Exec(ctx, `
		update delivery_runs set kind = 'pr_checks', workflow_path = coalesce(workflow_path, $3)
		where repo = $1 and run_id = $2 and kind = 'deploy'`, repo, runID, workflowPath); err != nil {
		return fmt.Errorf("classify run %d as a PR-checks run: %w", runID, err)
	}
	return nil
}

func storedCheckRunCompleted(ctx context.Context, tx pgx.Tx, repo string, runID int64, attempt int) (bool, error) {
	var current bool
	err := tx.QueryRow(ctx, `
		select kind = 'pr_checks' and run_attempt is not distinct from $3::integer and completed_at is not null
		from delivery_runs where repo = $1 and run_id = $2`, repo, runID, attempt).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the stored run %d: %w", runID, err)
	}
	return current, nil
}

func checkGapsOf(ctx context.Context, pool *store.Pool, repo string, runs []FetchedRun, rereadProved bool) ([]FetchedRun, error) {
	if rereadProved {
		return runs, nil
	}
	proved, err := listedRunIDsSkippingJobs(ctx, pool, repo, runs, `r.run_attempt is not distinct from listed.attempt and `+checkRunProved)
	if err != nil {
		return nil, err
	}
	gaps := make([]FetchedRun, 0, len(runs)-len(proved))
	for _, run := range runs {
		if !proved[run.RunID] {
			gaps = append(gaps, run)
		}
	}
	return gaps, nil
}

const checkRunProved = `r.kind = 'pr_checks' and r.completed_at is not null and ` + runJobsProofHolds

func (r *Reconcile) readCheckGaps(ctx context.Context, owner, repo string, settings DeliverySettings, request *DeliveryCheckCatchup, now time.Time) (bool, error) {
	rows, err := r.pool.Query(ctx, `
		select g.run_id, greatest(g.attempt, r.run_attempt)
		from delivery_check_catchup_gaps g
		left join delivery_runs r on r.repo = $3 and r.run_id = g.run_id
		where g.repo = $1 and g.requested_at = $2 and g.outcome is null
		order by g.last_tried_at nulls first, g.run_id`,
		request.repo, request.RequestedAt, settings.DeployRepo)
	if err != nil {
		return false, fmt.Errorf("list the open gaps: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkGap, error) {
		var gap checkGap
		return gap, row.Scan(&gap.runID, &gap.attempt)
	})
	if err != nil {
		return false, fmt.Errorf("list the open gaps: %w", err)
	}
	for _, gap := range open {
		if ctx.Err() != nil {
			break
		}
		err := r.readCheckGap(ctx, owner, repo, settings, request, gap, now)
		switch {
		case errors.Is(err, errCheckCatchupRetired):
			return false, err
		case errors.Is(err, githubreads.ErrBudgetSpent):
			return true, nil
		case err != nil:
			r.logger().Warn("dispatch delivery: check catch-up: read a gap; the next pass reads it again",
				"repo", settings.DeployRepo, "run_id", gap.runID, "error", githubapp.ShownErr(err))
			if _, limited := githubapp.AsRateLimit(err); limited {
				return false, nil
			}
		}
	}
	return false, nil
}

func (r *Reconcile) tryCheckGap(ctx context.Context, request *DeliveryCheckCatchup, runID int64, now time.Time) (tries int, open bool, err error) {
	err = r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			update delivery_check_catchup_gaps set tries = tries + 1, last_tried_at = $4
			where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null
			returning tries`, request.repo, request.RequestedAt, runID, now).Scan(&tries)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("record the try of run %d: %w", runID, err)
		}
		open = true
		return nil
	})
	return tries, open, err
}

type checkGapReads struct {
	run, repository *int
	repositoryError *string
}

func (r *Reconcile) recordCheckGapUnavailable(ctx context.Context, request *DeliveryCheckCatchup, settings DeliverySettings, runID int64, failedAttempt *int, reason string, reads checkGapReads) error {
	repoFull := settings.DeployRepo
	var recorded, later bool
	if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		var err error
		if later, err = lockCheckRunForSettlement(ctx, tx, repoFull, runID, settings.PRChecksWorkflowPath, failedAttempt); err != nil || later {
			return err
		}
		tag, err := tx.Exec(ctx, `
			update delivery_check_catchup_gaps
			set outcome = 'unavailable', reason = $4, failed_attempt = $5, run_read_status = $6, repository_read_status = $7,
				repository_read_error = $8, `+clearCheckJobsListing+`
			where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null`,
			request.repo, request.RequestedAt, runID, reason, failedAttempt, reads.run, reads.repository, reads.repositoryError)
		if err != nil {
			return fmt.Errorf("record the gap of run %d unavailable: %w", runID, err)
		}
		recorded = tag.RowsAffected() == 1
		return nil
	}); err != nil {
		return err
	}
	if later {
		return fmt.Errorf("run %d: attempt %s answered %s, but Dispatch holds a later attempt; the gap stays open",
			runID, attemptText(failedAttempt), reason)
	}
	if recorded {
		r.logger().Error("dispatch delivery: check catch-up: run unavailable", "repo", repoFull, "requested_at", request.RequestedAt,
			"run_id", runID, "failed_attempt", logged(failedAttempt), "reason", reason)
		r.checkCatchup.countUnavailable(reason)
	}
	return nil
}

// settleCheckGapOfMissingRun decides a gap whose run's read answered 404: it reads the repository in
// the same pass, and records the run deleted where that read answers 200 naming the repository,
// else unavailable with both reads. A refusal of the pass's own budget, a rate limit or a
// cancellation of the repository's read leaves the gap open.
func (r *Reconcile) settleCheckGapOfMissingRun(ctx context.Context, owner, repo string, request *DeliveryCheckCatchup, settings DeliverySettings, gap checkGap) error {
	runStatus, repository := http.StatusNotFound, settings.DeployRepo
	reads := checkGapReads{run: &runStatus}
	token, err := r.github.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return fmt.Errorf("run %d answered 404; mint the token to read %s: %w", gap.runID, repository, err)
	}
	body, status, header, err := readGitHubPage(ctx, r.clock, r.github, token, githubapp.RepoPath(owner, repo))
	if err == nil {
		err = githubapp.CheckResponse(status, header, body)
	}
	_, limited := githubapp.AsRateLimit(err)
	if limited || errors.Is(err, githubreads.ErrBudgetSpent) || ctx.Err() != nil {
		return fmt.Errorf("run %d answered 404; read %s: %w", gap.runID, repository, err)
	}
	if status != 0 {
		reads.repository = &status
	}
	if err == nil {
		var answer struct {
			FullName string `json:"full_name"`
		}
		if decodeErr := json.Unmarshal(body, &answer); decodeErr != nil {
			err = fmt.Errorf("decode the repository's read: %w", decodeErr)
		} else if !strings.EqualFold(answer.FullName, repository) {
			err = fmt.Errorf("the repository's read names %q", answer.FullName)
		}
	}
	if err != nil {
		shown := githubapp.ShownErr(err).Error()
		reads.repositoryError = &shown
		return r.recordCheckGapUnavailable(ctx, request, settings, gap.runID, gap.attempt, checkGapRunNotFound, reads)
	}
	var recorded, later bool
	if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		var err error
		if later, err = lockCheckRunForSettlement(ctx, tx, repository, gap.runID, settings.PRChecksWorkflowPath, gap.attempt); err != nil || later {
			return err
		}
		tag, err := tx.Exec(ctx, `
			update delivery_check_catchup_gaps
			set outcome = 'deleted', run_read_status = $4, repository_read_status = $5, `+clearCheckJobsListing+`
			where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null`,
			request.repo, request.RequestedAt, gap.runID, runStatus, status)
		if err != nil {
			return fmt.Errorf("record the gap of run %d deleted: %w", gap.runID, err)
		}
		recorded = tag.RowsAffected() == 1
		return nil
	}); err != nil {
		return err
	}
	if later {
		return fmt.Errorf("run %d answered 404, but Dispatch holds a later attempt than %s; the gap stays open", gap.runID, attemptText(gap.attempt))
	}
	if recorded {
		r.logger().Info("dispatch delivery: check catch-up: run deleted", "repo", repository, "requested_at", request.RequestedAt,
			"run_id", gap.runID, "attempt", logged(gap.attempt), "run_read_status", runStatus, "repository_read_status", status)
	}
	return nil
}

// dropCheckGapOfOtherWorkflow drops the gap of a run whose read GitHub answers under another
// workflow, path: the run is outside the request's population. It drops the gap where Dispatch
// stores no row of the run (it writes none), stores one with no workflow path (it records path
// there, so no later enumeration owes the run again), or stores one that already names path. A
// stored row naming a third workflow is a contradiction no read settles: the gap stays open.
func (r *Reconcile) dropCheckGapOfOtherWorkflow(ctx context.Context, request *DeliveryCheckCatchup, settings DeliverySettings, runID int64, path string) (bool, error) {
	var dropped, stored bool
	err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		if err := lockCheckRunKey(ctx, tx, settings.DeployRepo, runID); err != nil {
			return fmt.Errorf("lock run %d against insertion: %w", runID, err)
		}
		var storedPath *string
		err := tx.QueryRow(ctx, `select workflow_path from delivery_runs where repo = $1 and run_id = $2 for no key update`,
			settings.DeployRepo, runID).Scan(&storedPath)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return fmt.Errorf("read the stored run %d: %w", runID, err)
		case storedPath == nil:
			stored = true
			if _, err := tx.Exec(ctx, `update delivery_runs set workflow_path = $3 where repo = $1 and run_id = $2 and workflow_path is null`,
				settings.DeployRepo, runID, path); err != nil {
				return fmt.Errorf("record workflow %s on the stored run %d: %w", path, runID, err)
			}
		case *storedPath == path:
			stored = true
		default:
			return nil
		}
		if _, err := tx.Exec(ctx, `delete from delivery_check_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null`,
			request.repo, request.RequestedAt, runID); err != nil {
			return fmt.Errorf("drop the gap of run %d: %w", runID, err)
		}
		dropped = true
		return nil
	})
	if dropped {
		r.logger().Info("dispatch delivery: check catch-up: GitHub's read of the run names another workflow; the run is no gap",
			"repo", settings.DeployRepo, "requested_at", request.RequestedAt, "run_id", runID, "workflow_path", path, "stored", stored)
	}
	return dropped, err
}

func (r *Reconcile) readCheckGap(ctx context.Context, owner, repo string, settings DeliverySettings, request *DeliveryCheckCatchup, gap checkGap, now time.Time) error {
	repoFull, workflowPath := settings.DeployRepo, settings.PRChecksWorkflowPath
	tries, open, err := r.tryCheckGap(ctx, request, gap.runID, now)
	if err != nil || !open {
		return err
	}
	run, err := FetchWorkflowRun(ctx, r.clock, r.github, owner, repo, gap.runID)
	switch {
	case errors.Is(err, errRunGone):
		gone := http.StatusGone
		return r.recordCheckGapUnavailable(ctx, request, settings, gap.runID, gap.attempt, checkGapRunNotFound, checkGapReads{run: &gone})
	case errors.Is(err, ErrRunNotFound):
		return r.settleCheckGapOfMissingRun(ctx, owner, repo, request, settings, gap)
	case err != nil:
		return fmt.Errorf("read run %d: %w", gap.runID, err)
	}
	if !workflowPathIs(run.Path, workflowPath) {
		if dropped, err := r.dropCheckGapOfOtherWorkflow(ctx, request, settings, gap.runID, run.Path); err != nil || dropped {
			return err
		}
		return fmt.Errorf("run %d: GitHub names its workflow %q: %w", gap.runID, run.Path, errCheckRunOfOtherWorkflow)
	}
	if run.RunAttempt == nil || *run.RunAttempt <= 0 {
		return fmt.Errorf("run %d: %w", gap.runID, errCheckAttemptUnknown)
	}
	attempt := *run.RunAttempt
	if gap.attempt != nil && attempt < *gap.attempt {
		return fmt.Errorf("run %d: GitHub answers attempt %d, older than the gap's attempt %d", gap.runID, attempt, *gap.attempt)
	}
	var jobs []FetchedJob
	if run.CompletedAt != nil {
		if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
			later, err := lockStoredCheckRun(ctx, tx, repoFull, gap.runID, workflowPath, &attempt)
			if err != nil {
				return err
			}
			if later {
				return fmt.Errorf("run %d: GitHub answers attempt %d, but Dispatch holds a later attempt; the jobs read is skipped", gap.runID, attempt)
			}
			return nil
		}); err != nil {
			return err
		}
		jobs, err = r.readCheckGapJobs(ctx, owner, repo, request, gap.runID, attempt)
		var reason string
		switch {
		case errors.Is(err, errCheckJobsListingChanged):
			return r.recordCheckGapUnavailable(ctx, request, settings, gap.runID, &attempt, checkGapJobsListingChanged, checkGapReads{})
		case errors.Is(err, ErrRunNotFound):
			reason = checkGapJobsNotFound
		case errors.Is(err, errAttemptJobsEmptyUnproved):
			reason = checkGapJobsEmptyUnproved
		}
		switch {
		case reason != "" && tries >= checkCatchupGapTries:
			return r.recordCheckGapUnavailable(ctx, request, settings, gap.runID, &attempt, reason, checkGapReads{})
		case err != nil:
			return err
		}
	}
	var kept error
	closed := false
	err = r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		if _, err := lockCheckRunForSettlement(ctx, tx, repoFull, gap.runID, workflowPath, &attempt); err != nil {
			return err
		}
		if err := classifyCheckRun(ctx, tx, repoFull, gap.runID, run.Path); err != nil {
			return err
		}
		stored, err := storeRunNotOlder(ctx, tx, StoredRun(repoFull, DeliveryRunKindPRChecks, run))
		if err != nil || !stored.jobsDue {
			return err
		}
		current, err := storedCheckRunCompleted(ctx, tx, repoFull, gap.runID, attempt)
		if err != nil || !current {
			return err
		}
		if len(jobs) == 0 {
			if err := writeEmptyCheckJobsProof(ctx, tx, repoFull, gap.runID, attempt); err != nil {
				return err
			}
			closed = true
			return closeCheckGap(ctx, tx, request, gap.runID)
		}
		runJobs := RunJobs(repoFull, gap.runID, jobs, settings.Production())
		if err := upsertRunJobs(ctx, tx, repoFull, gap.runID, &attempt, runJobs, listedNumbered(attempt)); err != nil {
			kept = err
			return nil
		}
		if err := keepOnlyCheckJobs(ctx, tx, repoFull, gap.runID, attempt, runJobs); err != nil {
			return err
		}
		var proved bool
		if err := tx.QueryRow(ctx, `select exists (select from delivery_runs r where r.repo = $1 and r.run_id = $2 and r.run_attempt = $3 and `+checkRunProved+`)`,
			repoFull, gap.runID, attempt).Scan(&proved); err != nil {
			return fmt.Errorf("read the proof of run %d attempt %d: %w", gap.runID, attempt, err)
		}
		if !proved {
			return nil
		}
		closed = true
		return closeCheckGap(ctx, tx, request, gap.runID)
	})
	if err == nil && !closed && run.CompletedAt != nil {
		err = r.clearCheckJobsListing(ctx, request, gap.runID)
	}
	if err != nil {
		return err
	}
	return kept
}

func writeEmptyCheckJobsProof(ctx context.Context, tx pgx.Tx, repo string, runID int64, attempt int) error {
	if _, err := tx.Exec(ctx, `delete from delivery_run_jobs where repo = $1 and run_id = $2`, repo, runID); err != nil {
		return fmt.Errorf("drop the job rows of run %d, whose attempt %d ran no job: %w", runID, attempt, err)
	}
	if _, err := tx.Exec(ctx, `
		update delivery_runs
		set jobs_final_attempt = $3, jobs_final_digest = null, jobs_complete_attempt = $3, jobs_unfetchable_at = null,
			jobs_unfetchable_reason = null, jobs_unfetchable_attempt = null, jobs_unfetchable_attempt_at = null
		where repo = $1 and run_id = $2 and run_attempt = $3`, repo, runID, attempt); err != nil {
		return fmt.Errorf("record that attempt %d of run %d ran no job: %w", attempt, runID, err)
	}
	return nil
}

func keepOnlyCheckJobs(ctx context.Context, tx pgx.Tx, repo string, runID int64, attempt int, jobs []DeliveryRunJob) error {
	names := make([]string, len(jobs))
	for i, job := range jobs {
		names[i] = job.Name
	}
	tag, err := tx.Exec(ctx, `delete from delivery_run_jobs where repo = $1 and run_id = $2 and not (name = any($3::text[]))`, repo, runID, names)
	if err != nil {
		return fmt.Errorf("drop the job rows of run %d that attempt %d's numbered listing does not name: %w", runID, attempt, err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update delivery_runs r set jobs_final_digest = `+runJobsDigest+`
		where r.repo = $1 and r.run_id = $2 and r.jobs_final_attempt = $3`, repo, runID, attempt); err != nil {
		return fmt.Errorf("record the digest of the jobs of run %d: %w", runID, err)
	}
	return nil
}
