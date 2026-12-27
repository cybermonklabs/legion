package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
// rereads the runs Dispatch already holds proved (RereadProved), and the enumeration's outcome.
// An unknown request lacks the listing evidence the merge gate requires, although its validated
// windows can still supply gaps to repair. The gate requires open and unavailable to both be 0.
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
// A new request pins its listing bounds and selects the newest stored PR-checks run created
// inside them. An ordinary request gets its lower bound from the old poll's progress or the
// history floor. A reread starts at the creation of reread_from_run_id. When that run is absent
// from Dispatch and the request has no explicit lower bound, the first pass resolves it from
// GitHub. The request's time bounds both kinds. If Dispatch held no run in the window, the first
// listing to name one supplies the planted run. Only a complete listing can mark it as seen.
// A request with no validated page or no sighting of its planted run ends unknown.
// The listing halves its window until each part holds at most 500 runs or lasts under two seconds.
// Each part must hold exactly the runs GitHub counts, each once and inside the part's bounds.
// After each part listed so, the pass records its bounds and page count with its gaps and cursor.
// A later pass lists on from a second after listed_through, so a pass the budget or a
// failure ends keeps the windows it finished and no pass lists them again. Once the last window is
// recorded, the pass adds the stored PR-checks runs created in the whole window that are gaps, of
// the request's workflow alone: a stored row whose workflow_path names another workflow is none,
// and so is one that names no path (stored before Dispatch recorded paths) unless the listing names
// its run. A run is a gap unless the listing's own rule would skip reading its jobs
// (ListRunIDsSkippingJobs): the attempt completed, and the stored row holds that attempt with a
// final jobs proof its job rows still match, or with the jobs-unfetchable mark
// MarkRunJobsUnfetchable wrote for that attempt, so a mark of attempt 1 hides no completed attempt
// 2; and, in the same read of the row, the stored row is a PR-checks run of that attempt,
// completed. A request with RereadProved skips no run on that rule: every run of the listing and
// every stored run of the request's workflow in the window is a gap, so a proof the release
// before's listing wrote from the latest attempt's jobs is read again. A stored run is judged at
// its stored attempt and completion, a listed run at the listed ones, and a run both name is owed
// the later attempt.
//
// Each pass with the request enumerated reads its open gaps least recently tried first: those no
// pass has tried, then by last_tried_at, each group in run order. Before its first GitHub request
// for a gap, the pass commits the gap's try in a statement of its own (tries + 1, and the pass's
// time as last_tried_at), so a pass cancelled before the read keeps it and the next pass reads
// other gaps first. It reads the run by its id, never as a listing named it. A different ID or
// an attempt older than the one listed or stored leaves the gap open with a warning. For a
// completed attempt, including one newer than expected, it checks and locks the stored row if
// it exists. It skips the jobs read if that row holds a later attempt; it does not wait for a
// first insert until settlement. No lock is held during the numbered jobs read, which refuses
// jobs that name a different run or attempt. Before writing, it locks the run key and then the
// stored row. The gap stays open if GitHub or the stored row names another workflow path.
// The transaction decides the row's classification and its facts apart. It first classifies a row
// stored as a deploy run of the PR-checks path as a PR-checks run, changing its kind alone (and
// recording GitHub's path where the row names none). It then writes the run's facts only where
// they are newer than the stored row by checkRunNewer's order, so a later attempt or a later
// completion of the same attempt is kept, and the jobs, also where Dispatch already holds that
// attempt completed. A gap closes only on that write, in that
// transaction: where the row is then a PR-checks run of the attempt read, with a completion, and
// holds the final jobs proof the write of the numbered listing took, or where GitHub's run read
// says the attempt completed and its numbered listing proves an empty attempt: one page that lists
// no job, names a total_count of exactly 0 and carries no Link header
// (githubapp.ErrEmptyPageLinksNext). No proof that Dispatch already stores closes a gap, whichever
// release, listing or envelope wrote it.
//
// A gap GitHub cannot answer becomes unavailable, never closed, with its reason and the attempt
// that failed (failed_attempt): run_not_found where the run's read answers 404 or 410, for the
// gap's attempt; jobs_not_found where the run's read succeeds and the numbered jobs listing of the
// attempt it names answers 404 at the gap's fifth try or a later one; jobs_empty_unproved where that
// listing lists no job and proves no empty attempt (a total_count missing or other than 0, or a
// Link header on the empty page) at the gap's fifth try or a later one. Before it records a reason,
// the pass takes the same locks as for proof, even if the stored row does not exist, and keeps the
// gap open where Dispatch holds a later attempt than the one that failed. Each is recorded once,
// logged once at ERROR (`dispatch delivery: check catch-up: run unavailable`, naming
// failed_attempt) and counted once on envoy_dispatch_delivery_check_catchup_unavailable_total.
// Every other outcome keeps it open: a run
// still in progress, a run GitHub names no attempt of, a later attempt Dispatch already holds, a
// failed or partial jobs listing, a jobs write that proves nothing, a missing installation and any
// other failure. A rate limit ends the pass's reads, and so does the pass's budget of
// CheckCatchupRequestsPerPass.
//
// Each pass that finds the request in scope and unfinished then counts its gaps by outcome into
// open, closed and unavailable, and logs one INFO line, `dispatch delivery: check catch-up`, with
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
// Which write wins each fact the catch-up writes, beside the intake and the history import of this
// release and the writes of the releases before (UpsertRun and UpsertRunJobs state theirs):
//
//   - kind, and workflow_path where the row names none: set to pr_checks only on a row stored as a
//     deploy run that GitHub's read places under the request's PR-checks path, under the row's lock
//     and the settings fence. Both releases decide kind from the saved settings, which name that
//     path for PR checks and not for deploys while the request is in scope, so neither writes
//     deploy over it.
//   - The attempt snapshot: written with GitHub's status and updated_at through checkRunNewer, as
//     the intake and the history import write a PR-checks run, so no write of the catch-up lowers
//     the row, and the trigger delivery_runs_keep_newer_check_run never takes it for a write without
//     that order.
//   - Job rows and the final jobs proof: written as UpsertRunJobs writes a numbered listing, under
//     the row's lock, and only where the row is then a pr_checks row of the attempt read, completed.
//   - delivery_check_catchups and delivery_check_catchup_gaps: the catch-up alone writes them, each
//     write under the settings fence, and a gap's outcome once, where it is null. The release before
//     never names them, and no guard of a write or of a jobs skip of delivery_runs or
//     delivery_run_jobs reads them, so a stale value there only adds or orders a read.
//
// The catch-up writes no jobs-unfetchable mark.
type DeliveryCheckCatchup struct {
	RequestedAt   time.Time  `json:"requested_at"`
	WorkflowPath  *string    `json:"workflow_path"`
	RereadProved  bool       `json:"reread_proved"`
	EnumeratedAt  *time.Time `json:"enumerated_at"`
	Gaps          *int       `json:"gaps"`
	Open          *int       `json:"open"`
	Closed        *int       `json:"closed"`
	Unavailable   *int       `json:"unavailable"`
	Outcome       string     `json:"outcome"`
	UnknownReason *string    `json:"unknown_reason"`

	repo                                      string
	settingsSavedAt                           *time.Time
	rereadFromRunID                           *int64
	listingSince, listingUntil, listedThrough *time.Time
	listingPages                              int
	listingWindows                            []byte
	plantedRunID                              *int64
	plantedRunSeen                            bool
}

// NewestCheckCatchup answers the newest PR-checks catch-up request of repo, its name matched
// without regard to case, whatever settings it belongs to, or nil where there is none.
func NewestCheckCatchup(ctx context.Context, q store.Queryer, repo string) (*DeliveryCheckCatchup, error) {
	var request DeliveryCheckCatchup
	err := q.QueryRow(ctx, `
		select repo, requested_at, workflow_path, reread_proved, settings_saved_at, reread_from_run_id, listing_since, listing_until, listed_through,
			enumerated_at, gaps, open, closed, unavailable, listing_pages, listing_windows, planted_run_id, planted_run_seen, unknown_reason
		from delivery_check_catchups where lower(repo) = lower($1) order by requested_at desc, repo limit 1`, repo).
		Scan(&request.repo, &request.RequestedAt, &request.WorkflowPath, &request.RereadProved, &request.settingsSavedAt,
			&request.rereadFromRunID, &request.listingSince, &request.listingUntil, &request.listedThrough, &request.EnumeratedAt, &request.Gaps, &request.Open,
			&request.Closed, &request.Unavailable, &request.listingPages, &request.listingWindows, &request.plantedRunID, &request.plantedRunSeen, &request.UnknownReason)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the PR-checks catch-up request of %s: %w", repo, err)
	}
	request.Outcome = checkCatchupPending
	if request.EnumeratedAt != nil && (request.listingPages == 0 || !request.plantedRunSeen || len(request.listingWindows) <= len("[]")) {
		reason := "unverified_legacy_listing"
		request.UnknownReason = &reason
	}
	switch {
	case request.UnknownReason != nil:
		request.Outcome = checkCatchupUnknown
	case request.EnumeratedAt != nil:
		request.Outcome = checkCatchupEnumerated
	}
	return &request, nil
}

// GateAnswer is the request as the settings routes answer it. An unknown request answers no
// enumeration and no gap counts, so its open 0 never reads as an enumeration that owes nothing.
func (request *DeliveryCheckCatchup) GateAnswer() *DeliveryCheckCatchup {
	if request == nil || request.Outcome != checkCatchupUnknown {
		return request
	}
	answer := *request
	answer.EnumeratedAt, answer.Gaps, answer.Open, answer.Closed, answer.Unavailable = nil, nil, nil, nil, nil
	return &answer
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
	return (request.UnknownReason != nil || request.EnumeratedAt != nil) && (request.Open == nil || *request.Open == 0)
}

// CheckCatchupRequestsPerPass is the budget of GitHub requests one reconcile pass spends on a
// PR-checks catch-up (githubreads.WithBudget, around the whole catch-up): the GitHub client spends
// one on each request it sends under it, a cold token's installation lookup and mint, each listing
// page, run read and jobs page, each retry and each redirect hop included, and refuses each request
// past it, which ends the pass's reads (capped). So the worst pass sends exactly this many. A pass
// runs once a ReconcileInterval and a restart runs one at once, so an hour sends at most 1,200
// requests, or 1,300 with a restart's extra pass, about a quarter of the 5,000 an hour that GitHub
// gives an App installation at the least; the history import, the intakes and the pass's other
// steps spend from the same installation budget. A listing window of at most 500 runs takes at most
// 50 pages. From the ordinary BackfillWindow bound, at most 21 first pages reach such a window, so
// a pass with a cold token and no retry or redirect records at least one window, unless GitHub
// counts over 500 runs created within two seconds. A gap costs one run read
// and, once its run completed, one jobs page per 40 jobs: a pass reads 100 gaps of runs in
// progress, or 50 of completed runs with up to 40 jobs, a token's requests fewer. The next pass
// lists on from the last window recorded, and the gaps left unread stay open, read before the gaps
// this pass tried.
const CheckCatchupRequestsPerPass = 100

const (
	checkCatchupPending    = "pending"
	checkCatchupEnumerated = "enumerated"
	checkCatchupUnknown    = "unknown"
)

const (
	checkCatchupGapTries      = 5
	checkCatchupStalledPasses = 5
	checkCatchupGapAgeAlert   = 24 * time.Hour
	checkCatchupRecordTimeout = 10 * time.Second
)

const (
	checkGapRunNotFound       = "run_not_found"
	checkGapJobsNotFound      = "jobs_not_found"
	checkGapJobsEmptyUnproved = "jobs_empty_unproved"
	checkCatchupEnumeration   = "enumeration"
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
// jobs_empty_unproved). envoy_dispatch_delivery_check_catchup_stalled_total{stage} counts each pass,
// from the fifth in a row, whose listing of an unenumerated request neither recorded a window nor
// finished the enumeration (stage enumeration).
// envoy_dispatch_delivery_check_catchup_oldest_open_gap_seconds reads, as of the last pass, the age
// of the oldest open gap of the request in scope, 0 with none. A process creates them once and
// gives them to its Reconcile.
func NewCheckCatchupMetrics(registry *metrics.Registry) *CheckCatchupMetrics {
	return &CheckCatchupMetrics{
		unavailable: registry.NewFixedCounter("envoy_dispatch_delivery_check_catchup_unavailable_total",
			"PR-checks catch-up gaps a reconcile pass recorded as unavailable, each once, by reason: run_not_found (the run's read answered 404 or 410), jobs_not_found (the numbered jobs listing of the attempt the run's read named answered 404 at the gap's fifth try or later), jobs_empty_unproved (that listing listed no job and proved no empty attempt, a total_count of exactly 0 and no Link header, at the gap's fifth try or later). Dispatch records an unavailable gap only when it holds no later attempt. Each also logs \"dispatch delivery: check catch-up: run unavailable\" at ERROR with repo, requested_at, run_id, failed_attempt and reason",
			metrics.Label{Name: "reason", Values: []string{checkGapRunNotFound, checkGapJobsNotFound, checkGapJobsEmptyUnproved}}),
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
	errCheckRunOfOtherWorkflow = errors.New("the run belongs to a workflow other than the catch-up's PR-checks workflow, so the catch-up writes nothing of it")
	errCheckListingUnobserved  = errors.New("GitHub returned no verifiable listing page")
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
	case errors.Is(err, errCheckCatchupRetired):
	case capped:
	case err != nil && request.EnumeratedAt == nil:
		r.logger().Warn("dispatch delivery: check catch-up: enumerate the gaps; the next pass lists on from the last window recorded",
			"repo", repoFull, "requested_at", request.RequestedAt, "listed_through", logged(request.listedThrough), "error", githubapp.ShownErr(err))
	case err != nil:
		r.logger().Warn("dispatch delivery: check catch-up: read the open gaps", "repo", repoFull, "requested_at", request.RequestedAt, "error", err)
	}
	if !errors.Is(err, errCheckCatchupRetired) {
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkCatchupRecordTimeout)
		stalled := enumerating && request.EnumeratedAt == nil && request.UnknownReason == nil && !listedPast(request.listedThrough, listedBefore)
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
		"outcome", request.Outcome, "unknown_reason", logged(request.UnknownReason), "enumerated", request.EnumeratedAt != nil,
		"gaps", logged(request.Gaps), "open", logged(request.Open),
		"closed", logged(request.Closed), "unavailable", logged(request.Unavailable),
		"requests", githubreads.Spent(ctx), "capped", capped)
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
	var open, closed, unavailable int
	if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			update delivery_check_catchups c
			set open = counted.open, closed = counted.closed, unavailable = counted.unavailable
			from (
				select count(*) filter (where g.outcome is null)::integer as open,
					count(*) filter (where g.outcome = 'closed')::integer as closed,
					count(*) filter (where g.outcome = 'unavailable')::integer as unavailable
				from delivery_check_catchup_gaps g where g.repo = $1 and g.requested_at = $2
			) as counted
			where c.repo = $1 and c.requested_at = $2
			returning c.open, c.closed, c.unavailable`, request.repo, request.RequestedAt).Scan(&open, &closed, &unavailable)
	}); err != nil {
		return fmt.Errorf("count the gaps by outcome: %w", err)
	}
	request.Open, request.Closed, request.Unavailable = &open, &closed, &unavailable
	return nil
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

func closeCheckGap(ctx context.Context, tx pgx.Tx, request *DeliveryCheckCatchup, runID int64) error {
	if _, err := tx.Exec(ctx, `
		update delivery_check_catchup_gaps set outcome = 'closed'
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
	if request.listingSince == nil || request.listingUntil == nil {
		until := request.RequestedAt.Truncate(time.Second)
		var since time.Time
		var err error
		switch {
		case request.listingSince != nil:
			since = *request.listingSince
		case request.RereadProved:
			since, err = r.checkRereadSince(ctx, owner, repo, repoFull, request)
		default:
			since, err = r.runsStepSince(ctx, DeliveryRunKindPRChecks, repoFull, workflowPath, runsStepScope(repoFull, workflowPath, settings.Production()), until)
		}
		if err != nil {
			return err
		}
		since = since.Truncate(time.Second)
		if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				update delivery_check_catchups set listing_since = coalesce(listing_since, $3), listing_until = coalesce(listing_until, $4),
					listed_through = case when listing_until is not null then listed_through end,
					listing_pages = case when listing_until is not null then listing_pages else 0 end,
					planted_run_id = coalesce(planted_run_id, delivery_check_catchups_plant($5, workflow_path,
						coalesce(listing_since, $3), coalesce(listing_until, $4)))
				where repo = $1 and requested_at = $2 and enumerated_at is null and unknown_reason is null
				returning listing_since, listing_until, planted_run_id, listed_through, listing_pages`, request.repo, request.RequestedAt, since, until, repoFull).
				Scan(&since, &until, &request.plantedRunID, &request.listedThrough, &request.listingPages)
		}); err != nil {
			return fmt.Errorf("record the start of the listing: %w", err)
		}
		request.listingSince, request.listingUntil = &since, &until
	}
	since, until := *request.listingSince, *request.listingUntil
	start := since
	if request.listedThrough != nil {
		start = request.listedThrough.Add(time.Second)
	}
	if !start.After(until) {
		err := r.listCheckRuns(ctx, owner, repo, workflowPath, start, until, checkCatchupWindowRuns, func(id int64) error {
			if request.plantedRunID != nil {
				return nil
			}
			return r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `
					update delivery_check_catchups set planted_run_id = coalesce(planted_run_id, $3)
					where repo = $1 and requested_at = $2 and enumerated_at is null and unknown_reason is null
					returning planted_run_id`, request.repo, request.RequestedAt, id).Scan(&request.plantedRunID)
			})
		}, func(windowSince, through time.Time, runs []FetchedRun, pages int) error {
			owed, err := checkGapsOf(ctx, r.pool, repoFull, runs, request.RereadProved)
			if err != nil {
				return fmt.Errorf("compare the listed PR-checks runs with the stored ones: %w", err)
			}
			seen := request.plantedRunID != nil && slices.ContainsFunc(runs, func(run FetchedRun) bool { return run.RunID == *request.plantedRunID })
			if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
				if err := recordCheckGaps(ctx, tx, request, owed, now); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `
					update delivery_check_catchups set listed_through = $3, listing_pages = listing_pages + $4::integer,
						listing_windows = listing_windows || jsonb_build_array(jsonb_build_object(
							'since', $5::timestamptz, 'until', $3::timestamptz, 'pages', $4::integer)),
						planted_run_seen = planted_run_seen or $6, stalled_passes = 0
					where repo = $1 and requested_at = $2 and enumerated_at is null and unknown_reason is null
						and listed_through is not distinct from $7::timestamptz`,
					request.repo, request.RequestedAt, through, pages, windowSince, seen, request.listedThrough)
				if err != nil {
					return fmt.Errorf("record how far the listing got: %w", err)
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("record how far the listing got: the request of %s at %s is gone, enumerated, or listed through %s already",
						request.repo, formatWindowBound(request.RequestedAt), formatWindowBound(through))
				}
				return nil
			}); err != nil {
				return err
			}
			request.listedThrough = &through
			request.listingPages += pages
			request.plantedRunSeen = request.plantedRunSeen || seen
			return nil
		})
		if errors.Is(err, errCheckListingUnobserved) {
			return r.markCheckCatchupUnknown(ctx, request, "unverifiable_listing_page")
		}
		if err != nil {
			return err
		}
	}
	if request.listingPages == 0 || request.listedThrough == nil || request.listedThrough.Before(until) {
		return r.markCheckCatchupUnknown(ctx, request, "no_complete_listing")
	}
	stored, err := storedCheckRuns(ctx, r.pool, repoFull, workflowPath, since, until)
	if err != nil {
		return fmt.Errorf("list the stored PR-checks runs created in the listing's window: %w", err)
	}
	storedGaps, err := checkGapsOf(ctx, r.pool, repoFull, stored, request.RereadProved)
	if err != nil {
		return fmt.Errorf("compare the stored PR-checks runs with the listing's rule: %w", err)
	}
	var unknown *string
	if !request.plantedRunSeen {
		reason := "planted_run_not_listed"
		unknown = &reason
	}
	var count int
	err = r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		if err := recordCheckGaps(ctx, tx, request, storedGaps, now); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			with owed as (select count(*)::integer as gaps from delivery_check_catchup_gaps where repo = $1 and requested_at = $2)
			update delivery_check_catchups c
			set enumerated_at = $3, gaps = owed.gaps, open = owed.gaps, closed = 0, unavailable = 0, stalled_passes = 0,
				unknown_reason = $4
			from owed where c.repo = $1 and c.requested_at = $2 and c.enumerated_at is null and c.unknown_reason is null
				and c.listed_through = c.listing_until and (c.listing_windows->0->>'since')::timestamptz = c.listing_since
			returning c.gaps`, request.repo, request.RequestedAt, now, unknown).Scan(&count)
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
	open, closed, unavailable := count, 0, 0
	request.EnumeratedAt, request.Gaps, request.Open, request.Closed, request.Unavailable = &now, &count, &open, &closed, &unavailable
	request.Outcome = checkCatchupEnumerated
	if unknown != nil {
		request.UnknownReason, request.Outcome = unknown, checkCatchupUnknown
	}
	return nil
}

func (r *Reconcile) markCheckCatchupUnknown(ctx context.Context, request *DeliveryCheckCatchup, reason string) error {
	err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			update delivery_check_catchups set unknown_reason = $3, stalled_passes = 0
			where repo = $1 and requested_at = $2 and enumerated_at is null and unknown_reason is null
				and listed_through is not distinct from $4::timestamptz
			returning unknown_reason`, request.repo, request.RequestedAt, reason, request.listedThrough).Scan(&request.UnknownReason)
	})
	if err == nil {
		request.Outcome = checkCatchupUnknown
	}
	return err
}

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
		if readErr != nil {
			return time.Time{}, fmt.Errorf("read the reread bound, run %d: %w", runID, readErr)
		}
		created = run.CreatedAt
	} else if err != nil {
		return time.Time{}, fmt.Errorf("read the creation time of the reread bound, run %d: %w", runID, err)
	}
	if created.IsZero() || created.After(request.RequestedAt) {
		return time.Time{}, fmt.Errorf("reread bound run %d has no creation time at or before the request", runID)
	}
	return created.Truncate(time.Second), nil
}

const checkCatchupWindowRuns = 500

func (r *Reconcile) listCheckRuns(ctx context.Context, owner, repo, workflowPath string, since, until time.Time, maxRuns int, plant func(int64) error, visit func(windowSince, windowUntil time.Time, runs []FetchedRun, pages int) error) error {
	scope := fmt.Sprintf("%s workflow runs for %s/%s", workflowPath, owner, repo)
	retry := pageRetry(r.clock)
	var leafSince time.Time
	var pages int
	newFetcher := func(since, until time.Time) func() ([]FetchedRun, int, error) {
		since, until = since.Truncate(time.Second), until.Truncate(time.Second)
		splitAt := wholeWindowLimit(since, until, maxRuns)
		leafSince, pages = since, 0
		consumed := false
		return func() ([]FetchedRun, int, error) {
			if consumed {
				return nil, 0, nil
			}
			consumed = true
			var runs []FetchedRun
			total, err := r.github.ListWorkflowRunsComplete(ctx, owner, repo, workflowPath, since, until, splitAt, retry, func(body []byte) (int, int, error) {
				var payload struct {
					Total *int              `json:"total_count"`
					Runs  []workflowRunItem `json:"workflow_runs"`
				}
				if err := json.Unmarshal(body, &payload); err != nil {
					return 0, 0, fmt.Errorf("%w: %w", errCheckListingUnobserved, err)
				}
				if payload.Runs == nil || payload.Total != nil && *payload.Total < 0 || plant != nil && payload.Total == nil {
					return 0, 0, errCheckListingUnobserved
				}
				for _, item := range payload.Runs {
					if item.ID <= 0 || item.CreatedAt.IsZero() || item.CreatedAt.Before(since) || item.CreatedAt.After(until) {
						return 0, 0, fmt.Errorf("run %d has creation time %s outside [%s, %s]", item.ID,
							formatWindowBound(item.CreatedAt), formatWindowBound(since), formatWindowBound(until))
					}
					if item.Path != "" && !workflowPathIs(item.Path, workflowPath) {
						return 0, 0, fmt.Errorf("run %d names workflow %q instead of %q", item.ID, item.Path, workflowPath)
					}
					if item.Repository != nil && !strings.EqualFold(item.Repository.FullName, owner+"/"+repo) {
						return 0, 0, fmt.Errorf("run %d names repository %q instead of %s/%s", item.ID, item.Repository.FullName, owner, repo)
					}
					runs = append(runs, fetchedRunFromItem(item))
				}
				if plant != nil && len(payload.Runs) > 0 {
					if err := plant(payload.Runs[0].ID); err != nil {
						return 0, 0, err
					}
				}
				pages++
				pageTotal := -1
				if payload.Total != nil {
					pageTotal = *payload.Total
				}
				return len(payload.Runs), pageTotal, nil
			})
			if total < 0 {
				total = len(runs)
			}
			return runs, total, err
		}
	}
	seen := map[int64]bool{}
	return walkWindowed(since, until, scope, maxRuns, newFetcher, func(windowUntil time.Time, window []FetchedRun) error {
		if pages == 0 {
			return errCheckListingUnobserved
		}
		for _, run := range window {
			if seen[run.RunID] {
				return fmt.Errorf("%s: GitHub listed run %d twice by the window ending %s", scope, run.RunID, formatWindowBound(windowUntil))
			}
			seen[run.RunID] = true
		}
		return visit(leafSince, windowUntil.Truncate(time.Second), window, pages)
	})
}

func storedCheckRuns(ctx context.Context, q store.Queryer, repo, workflowPath string, since, until time.Time) ([]FetchedRun, error) {
	rows, err := q.Query(ctx, `
		select r.run_id, r.run_attempt, r.completed_at, r.workflow_path from delivery_runs r
		where r.repo = $1 and r.kind = 'pr_checks' and r.workflow_path is not null and `+runCreatedAt+` between $2 and $3
		order by r.run_id`, repo, since, until)
	if err != nil {
		return nil, err
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (FetchedRun, error) {
		var run FetchedRun
		return run, row.Scan(&run.RunID, &run.RunAttempt, &run.CompletedAt, &run.Path)
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(runs, func(run FetchedRun) bool { return !workflowPathIs(run.Path, workflowPath) }), nil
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
	settled, err := listedRunIDsSkippingJobs(ctx, pool, repo, runs, checkRunCompleted)
	if err != nil {
		return nil, err
	}
	gaps := make([]FetchedRun, 0, len(runs)-len(settled))
	for _, run := range runs {
		if !settled[run.RunID] {
			gaps = append(gaps, run)
		}
	}
	return gaps, nil
}

const (
	checkRunCompleted = `r.kind = 'pr_checks' and r.completed_at is not null`
	checkRunProved    = checkRunCompleted + ` and ` + runJobsProofHolds
)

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

func (r *Reconcile) recordCheckGapUnavailable(ctx context.Context, request *DeliveryCheckCatchup, settings DeliverySettings, runID int64, failedAttempt *int, reason string) error {
	repoFull := settings.DeployRepo
	var recorded, later bool
	if err := r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		var err error
		if later, err = lockCheckRunForSettlement(ctx, tx, repoFull, runID, settings.PRChecksWorkflowPath, failedAttempt); err != nil || later {
			return err
		}
		tag, err := tx.Exec(ctx, `
			update delivery_check_catchup_gaps set outcome = 'unavailable', reason = $4, failed_attempt = $5
			where repo = $1 and requested_at = $2 and run_id = $3 and outcome is null`,
			request.repo, request.RequestedAt, runID, reason, failedAttempt)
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

func (r *Reconcile) readCheckGap(ctx context.Context, owner, repo string, settings DeliverySettings, request *DeliveryCheckCatchup, gap checkGap, now time.Time) error {
	repoFull, workflowPath := settings.DeployRepo, settings.PRChecksWorkflowPath
	tries, open, err := r.tryCheckGap(ctx, request, gap.runID, now)
	if err != nil || !open {
		return err
	}
	run, err := FetchWorkflowRun(ctx, r.clock, r.github, owner, repo, gap.runID)
	switch {
	case errors.Is(err, ErrRunNotFound) || errors.Is(err, errRunGone):
		return r.recordCheckGapUnavailable(ctx, request, settings, gap.runID, gap.attempt, checkGapRunNotFound)
	case err != nil:
		return fmt.Errorf("read run %d: %w", gap.runID, err)
	}
	if !workflowPathIs(run.Path, workflowPath) {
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
		var proved bool
		jobs, proved, err = readCountedAttemptJobs(ctx, pageRetry(r.clock), r.github, owner, repo, gap.runID, attempt)
		if err == nil && len(jobs) == 0 && !proved {
			err = fmt.Errorf("run %d attempt %d: %w", gap.runID, attempt, errAttemptJobsEmptyUnproved)
		}
		var reason string
		switch {
		case errors.Is(err, ErrRunNotFound):
			reason = checkGapJobsNotFound
		case errors.Is(err, errAttemptJobsEmptyUnproved):
			reason = checkGapJobsEmptyUnproved
		}
		switch {
		case reason != "" && tries >= checkCatchupGapTries:
			return r.recordCheckGapUnavailable(ctx, request, settings, gap.runID, &attempt, reason)
		case err != nil:
			return err
		}
	}
	var kept error
	err = r.fencedCheckWrite(ctx, request, func(tx pgx.Tx) error {
		if _, err := lockCheckRunForSettlement(ctx, tx, repoFull, gap.runID, workflowPath, &attempt); err != nil {
			return err
		}
		if err := classifyCheckRun(ctx, tx, repoFull, gap.runID, run.Path); err != nil {
			return err
		}
		stored, err := storeCheckRun(ctx, tx, StoredRun(repoFull, DeliveryRunKindPRChecks, run), run.Status, run.UpdatedAt)
		if err != nil || !stored.jobsDue {
			return err
		}
		current, err := storedCheckRunCompleted(ctx, tx, repoFull, gap.runID, attempt)
		if err != nil || !current {
			return err
		}
		if len(jobs) == 0 {
			return closeCheckGap(ctx, tx, request, gap.runID)
		}
		if err := upsertRunJobs(ctx, tx, repoFull, gap.runID, &attempt, RunJobs(repoFull, gap.runID, jobs, settings.Production()), listedNumbered(attempt)); err != nil {
			kept = err
			return nil
		}
		var proved bool
		if err := tx.QueryRow(ctx, `select exists (select from delivery_runs r where r.repo = $1 and r.run_id = $2 and r.run_attempt = $3 and `+checkRunProved+`)`,
			repoFull, gap.runID, attempt).Scan(&proved); err != nil {
			return fmt.Errorf("read the proof of run %d attempt %d: %w", gap.runID, attempt, err)
		}
		if !proved {
			return nil
		}
		return closeCheckGap(ctx, tx, request, gap.runID)
	})
	if err != nil {
		return err
	}
	return kept
}
