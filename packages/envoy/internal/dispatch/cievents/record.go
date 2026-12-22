package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The reasons a Gap gives (plan D5).
const (
	// GapUnresolved: two completed states of the run differ and no read answer has settled them.
	GapUnresolved = "unresolved"
	// GapBodyOmitted: the lane carried a delivery of the run or suite as a marker, its body left
	// out, and no read answer since has read it.
	GapBodyOmitted = "body_omitted"
	// GapGone: GitHub answered 404 or 410 to a read of the run or suite itself.
	GapGone = "gone"
	// GapSuiteMissing: a suite's completion is owed. The newest workflow-run attempt of the suite
	// the record holds is stored completed, and either a stored run names the suite and the record
	// does not hold it, or the record holds it not completed by that attempt (Suite.Current
	// false).
	GapSuiteMissing = "suite_missing"
	// GapSuiteRunning: the suite runs (plan D15's running-suite gap): a stored run names a suite
	// the record does not hold and the newest attempt of that suite it holds is not completed (or
	// none is held), or the record holds the suite not completed by its newest attempt
	// (Suite.Current false: in progress, or completed by an earlier attempt) and that attempt is
	// not stored completed. A held suite of another App that no stored run names is no gap: GitHub
	// queues one on every push for each App that may write checks (Suite.canHold). GitHub sends a
	// GitHub Actions suite's check_suite only once it completes, so this gap is normal while the
	// suite runs.
	GapSuiteRunning = "suite_running"
	// GapNoWorkflowRun: a GitHub Actions suite with no workflow-run attempt whose check_suite_id is
	// its id.
	GapNoWorkflowRun = "no_workflow_run"
	// GapAttemptMissing: a GitHub Actions suite whose attempts do not run from 1 without a hole.
	GapAttemptMissing = "attempt_missing"
	// GapSuiteShort: a suite whose current completion counts more runs of its newest attempt than
	// the record holds (Suite.Short).
	GapSuiteShort = "suite_short"
	// GapRepairGaveUp: the repair read an object it owed and gave up 24 hours after the event that
	// made it owed (ci_repair_needs' gave_up_at), the object still owed.
	GapRepairGaveUp = "repair_gave_up"
	// GapStatusBeforeLaneGap: at an open pull request's current head or a merge-group head, a status
	// context last stored before the greatest gap_to of the recorded lane gaps (ci_event_gaps): a
	// newer status of it may have been lost in the gap.
	GapStatusBeforeLaneGap = "status_before_lane_gap"
	// GapLaneNotActive: no activation of the lane is recorded yet (ci_lane_controls; INFRA-7179
	// spec v25), so the record reads no head whole. It touches every name of the head.
	GapLaneNotActive = "lane_not_active"
	// GapLaneSuspended: the lane's latest control is a suspension, recorded before copies went off,
	// so the record reads no head whole until the next activation. It touches every name.
	GapLaneSuspended = "lane_suspended"
	// GapBeforeActivation: a stored fact whose GitHub source time is not more than 5 minutes after
	// the latest activation's time, or unknown (INFRA-7179 spec v26): no proof that it is the newest
	// of its name or context, since a newer one may have come while the lane did not carry every
	// delivery. The source time is a status's created_at, a check run's suite's created_at (never
	// the run's started_at, which its App may set), a suite's created_at, and a workflow run
	// attempt's run_started_at, a job's that of its own attempt. A fact of the same name or context
	// made after supersedes it, and a complete backfill read made after the activation clears every
	// such gap of the head (ci_lane_covers).
	GapBeforeActivation = "before_activation"
	// GapHeadBeforeActivation: the head as a whole is held after the latest activation (INFRA-7179
	// spec v26): it holds a fact made before the activation by its GitHub source time, or held one
	// that a newer fact replaced (ci_lane_head_holds), so deliveries of it may have been lost before
	// the activation. It touches every name, and only a complete backfill read made after the
	// activation (ci_lane_covers) clears it.
	GapHeadBeforeActivation = "head_before_activation"
	GapCICopyNotApplied     = "ci_copy_not_applied"
)

// Gap is one entry of Head.Missing: what keeps the names it touches from reading as passed.
// SuiteID is the check suite it is of (0 where unknown or for a status context); Name the check-run
// name or status context it touches, "" where its names are not known; Reason one of the Gap
// reasons. FromStatus says a commit status alone holds it: a status context's own gap, or the head
// held as a whole by statuses alone. The check selection leaves such a gap out (Head.Checks), since
// a commit status proves no check; the merge window and the backfill read it.
type Gap struct {
	SuiteID    int64
	Name       string
	Reason     string
	FromStatus bool
}

// Head is the CI record of one head (lower(repo), sha): every run the record holds a state of,
// ordered by check-run id; every suite it holds a state of, ordered by id; Placed, the attempt of
// its suite's workflow run each run id is placed in, by the run's ci_workflow_jobs row or else the
// filter=latest listing that named it (listed_attempt), and no run's attempt inferred from its id;
// Statuses, the newest status of each context the record holds a status of, in any state, with its
// creator, by context;
// Known, whether the record holds any row of the head; StatusOnly, whether its only rows are
// commit statuses; Missing, its gaps; and Generation, the stream sequence of the newest stream
// position among its rows, epoch first.
type Head struct {
	Runs       []cievidence.CheckRun
	Suites     []Suite
	Placed     map[int64]int
	Statuses   []cievidence.Status
	Known      bool
	StatusOnly bool
	Missing    []Gap
	Generation uint64

	laneHolds []Gap // the lane's name holds, added to Missing after the record's own gaps (Read)
	anyBefore bool  // a stored fact of the head was made before the latest activation, by its source time
}

// Suite is one check suite as the record holds it (plan D4): the fields check_suite owns; its
// newest attempt, the highest run_attempt of the workflow-run attempts whose own check_suite_id is
// its id (1 with none held); CompletedAttempt, the newest attempt the record held when it stored the
// suite's completed state (0 while it is not stored completed); and Workflow, the facts its workflow
// run's attempts give, nil for a suite no attempt names (a suite of another App).
//
// Current and Short are the store's rule, the one the CI repair's needs read too (the functions
// ci_suite_current and ci_suite_short, plan D5). Current: the suite is stored completed by its newest
// attempt n. For n = 1 a completion always is; for n > 1 it is where its updated_at is after attempt
// n's run_started_at; where the two are the same second, or the start is not stored, lane order
// decides: the completion is current only where the intake stored it after attempt n's row
// (CompletedAttempt >= n) and no run placed in attempt n started or completed after its updated_at.
// A completion that is not current is an earlier attempt's, and the suite reads as running. Short:
// a current completion holds fewer check-run ids of its newest attempt than its
// latest_check_runs_count (decision 5): for attempt 1 every held id of the suite counts (every held
// id of a suite of another App, which has no attempts); for a later attempt n only the ids placed in
// attempt n (Head.Placed). Names play no part.
type Suite struct {
	ID, AppID                                   int64
	AppSlug, Status, Conclusion, HeadBranch     string
	LatestRuns, NewestAttempt, CompletedAttempt int
	ListsPullRequest                            bool
	UpdatedAt                                   time.Time
	Workflow                                    *Workflow
	Current, Short                              bool
}

// Workflow is what a suite's workflow-run attempts say of it: the newest attempt's workflow file,
// event and run id, and the attempts, oldest first, the newest 100.
type Workflow struct {
	Path, Event string
	RunID       int64
	Attempts    []Attempt
}

// Attempt is one attempt of a suite's workflow run: its number, its first start (zero where none is
// stored), and whether it is stored completed.
type Attempt struct {
	Number    int
	StartedAt time.Time
	Completed bool
}

// Whole reports whether no gap touches any name of the head.
func (h Head) Whole() bool { return len(h.Missing) == 0 }

// Touched is the first gap that touches the check-run name or status context name, and whether one
// does. A gap of a name touches that name; a gap whose names are not known touches every name of its
// suite and every name the record does not hold at the head, or every name where its suite is
// unknown.
func (h Head) Touched(name string) (Gap, bool) {
	for _, gap := range h.Touching(name) {
		return gap, true
	}
	return Gap{}, false
}

// Touching is every gap that touches the check-run name or status context name, in the order the
// record holds them. A caller that knows the App a name's runs must carry reads each gap's suite
// to leave out a suite of another App, whose runs prove nothing for the name (SelectionInput).
func (h Head) Touching(name string) []Gap {
	var touching []Gap
	for _, gap := range h.Missing {
		switch {
		case gap.Name != "":
			if gap.Name == name {
				touching = append(touching, gap)
			}
		case gap.SuiteID == 0 || !h.holds(name, 0) || h.holds(name, gap.SuiteID):
			touching = append(touching, gap)
		}
	}
	return touching
}

// holds reports whether the head holds a run named name of suite suiteID, or, for suiteID 0, a run
// of any suite or a status of that context.
func (h Head) holds(name string, suiteID int64) bool {
	if suiteID == 0 && slices.ContainsFunc(h.Statuses, func(status cievidence.Status) bool { return status.Context == name }) {
		return true
	}
	return slices.ContainsFunc(h.Runs, func(run cievidence.CheckRun) bool {
		return run.Name == name && (suiteID == 0 || run.CheckSuiteID == suiteID)
	})
}

// headRows reads every row of a head (plan D4) in two arms, each read through an index of its own:
// the rows under repo's spelling, without case (ci_check_runs_head), and the rows under another
// spelling whose repository id a row of repo's spelling names (ci_check_runs_repository_head), so
// a renamed repository's rows stay one head. The id is read in the first index's order, so the
// first row of the spelling that names one answers it.
const headRows = `select ` + runSelect + ` from ci_check_runs where lower(repo) = lower($1) and head_sha = $2
	union all
	select ` + runSelect + ` from ci_check_runs where head_sha = $2 and lower(repo) <> lower($1) and repository_id = (
		select repository_id from ci_check_runs where lower(repo) = lower($1) and repository_id <> 0
		order by lower(repo), head_sha limit 1)
	order by check_run_id`

// headSuites reads the suites of a head: each its runs name ($3), through the key, and each stored
// under repo's spelling at the commit (ci_check_suites_head), each with Suite.Current and
// Suite.Short by the store's functions.
const headSuites = `select ` + suiteSelect + `,
		coalesce(status = 'completed' and not stub and ci_suite_current(check_suite_id, updated_at, completed_attempt), false),
		coalesce(status = 'completed' and not stub and ci_suite_current(check_suite_id, updated_at, completed_attempt)
			and ci_suite_short(check_suite_id, latest_check_runs_count), false)
	from ci_check_suites
	where check_suite_id = any($3) or (lower(repo) = lower($1) and head_sha = $2) order by check_suite_id`

// heldSuite is a row of headSuites: the suite's row with its current and short (Suite).
type heldSuite struct {
	suiteRow
	current, short bool
}

func (r *heldSuite) scanTargets() []any {
	return append(r.suiteRow.scanTargets(), &r.current, &r.short)
}

// suiteAttempts reads the workflow-run attempts whose own check_suite_id is one of $1
// (ci_workflow_runs_suite).
const suiteAttempts = `select ` + attemptSelect + ` from ci_workflow_runs where check_suite_id = any($1) and not stub
	order by check_suite_id, run_attempt, run_id`

// runPlacements reads the attempt each of the runs $1 is placed in: its ci_workflow_jobs row's
// run_attempt, else the attempt a filter=latest listing answer placed it in (listed_attempt).
const runPlacements = `select r.check_run_id, coalesce(j.run_attempt, r.listed_attempt)::integer
	from ci_check_runs r left join ci_workflow_jobs j on j.job_id = r.check_run_id
	where r.check_run_id = any($1) and coalesce(j.run_attempt, r.listed_attempt) is not null`

// Read is the CI record of repo (owner/name) at the commit sha (plan D5): its runs, suites and
// placements, and Missing, every gap:
//
//   - a run the record holds unresolved, stored from a marker with no read since (body omitted),
//     or gone: a run of known name touches its own name; a gone run touches every name of its
//     suite; a run the record knows no name or suite of touches every name;
//   - a stored run names a suite the record does not hold (GapSuiteRunning while the newest
//     workflow-run attempt of the suite the record holds is not completed, else GapSuiteMissing);
//   - a GitHub Actions suite with no workflow-run attempt, or whose attempts do not run from 1
//     without a hole (the run keeps its newest 100, so a suite holding 100 counts from its oldest);
//   - a suite held but not completed by its newest attempt (Suite.Current), where it is GitHub
//     Actions' or names no App, or a stored run names it: GapSuiteMissing where that attempt is
//     stored completed, else GapSuiteRunning;
//   - a suite completed by its newest attempt and short of its runs (Suite.Short);
//   - a suite stored from a marker with no read since, or gone;
//   - a status context stored from a marker with no later status of it since (GapBodyOmitted);
//   - at an open pull request's current head or a merge-group head, a status context last stored
//     before the greatest gap_to of the recorded lane gaps (GapStatusBeforeLaneGap);
//   - an object whose repair gave up (GapRepairGaveUp, readGaveUp);
//   - while the lane is active and no backfill read made after its latest activation covered the
//     head, each stored fact made before that activation by its GitHub source time, of a name or
//     context no fact made after supersedes (GapBeforeActivation): a status context touches its
//     context; a check run, and a job, its run's name; a suite, and a workflow run attempt, its
//     suite's names;
//   - the lane's gap, added after every other gap, so a name's own gap is the one Touched answers:
//     before the first activation (GapLaneNotActive) or while suspended (GapLaneSuspended).
//
// A suite's gap touches its suite's names and every name the record does not hold at the head; a
// status context's gap touches that context. A stub row is no object of the head: a stub suite reads
// as a suite the record does not hold, and a gone stub of a run touches the names of the suite its
// workflow job names, and every name where none does.
func Read(ctx context.Context, q store.Queryer, repo, sha string) (Head, error) {
	lane, err := laneOf(ctx, q, repo, sha)
	if err != nil {
		return Head{}, fmt.Errorf("cievents: read the lane's state at %s@%s: %w", repo, sha, err)
	}
	cutoff, ruled := lane.cutoff()
	held, err := collect(ctx, q, headRows, func(r *runRow) []any { return r.scanTargets() }, repo, sha)
	if err != nil {
		return Head{}, fmt.Errorf("cievents: read the record of %s@%s: %w", repo, sha, err)
	}
	var head Head
	var newest position
	var gone []runRow
	var runIDs, named []int64
	for i := range held {
		r := &held[i]
		if r.Stub {
			if r.Gone {
				gone = append(gone, *r)
			}
			continue
		}
		head.Known = true
		newest.see(r.StreamEpoch, r.StreamSeq)
		runIDs = append(runIDs, r.ID)
		isNamed := r.Status != ""
		if isNamed {
			head.Runs = append(head.Runs, r.checkRun())
			if r.CheckSuiteID != 0 {
				named = append(named, r.CheckSuiteID)
			}
		}
		if r.Unresolved {
			head.Missing = append(head.Missing, Gap{SuiteID: r.CheckSuiteID, Name: r.Name, Reason: GapUnresolved})
		}
		if r.BodyOmitted {
			gap := Gap{Reason: GapBodyOmitted}
			if isNamed {
				gap.SuiteID, gap.Name = r.CheckSuiteID, r.Name
			}
			head.Missing = append(head.Missing, gap)
		}
		if r.Gone {
			gone = append(gone, *r)
		}
	}
	for _, r := range gone {
		if r.Stub {
			gap, err := stubGoneGap(ctx, q, r.ID)
			if err != nil {
				return Head{}, fmt.Errorf("cievents: read the record of %s@%s: %w", repo, sha, err)
			}
			head.Missing = append(head.Missing, gap)
			continue
		}
		head.Missing = append(head.Missing, head.goneGaps(r)...)
	}
	slices.Sort(named)
	named = slices.Compact(named)
	// A suite's GitHub created_at, where its row lacks it, is the one its runs' own deliveries
	// carried (check_run.check_suite.created_at).
	runSuites := map[int64]*time.Time{}
	for _, r := range held {
		if r.SuiteCreatedAt != nil {
			runSuites[r.CheckSuiteID] = r.SuiteCreatedAt
		}
	}
	suiteCreated, err := head.readSuites(ctx, q, repo, sha, named, runIDs, &newest, cutoff, ruled, runSuites)
	if err != nil {
		return Head{}, fmt.Errorf("cievents: read the suites of %s@%s: %w", repo, sha, err)
	}
	if ruled {
		if err := head.readRunSources(ctx, q, held, suiteCreated, cutoff); err != nil {
			return Head{}, fmt.Errorf("cievents: read the source times of %s@%s: %w", repo, sha, err)
		}
	}
	checksKnown := head.Known
	if err := head.readStatuses(ctx, q, repo, sha, &newest, cutoff, ruled); err != nil {
		return Head{}, fmt.Errorf("cievents: read the statuses of %s@%s: %w", repo, sha, err)
	}
	head.StatusOnly = head.Known && !checksKnown
	if err := head.readGaveUp(ctx, q, repo, sha, held); err != nil {
		return Head{}, fmt.Errorf("cievents: read the given-up repairs and receipt gaps of %s@%s: %w", repo, sha, err)
	}
	// The lane's holds follow the record's own gaps, so a name's own gap is the one Touched answers,
	// and the lane's own gap comes last. The head's hold is a status's (Gap.FromStatus) where only
	// statuses hold it: no hold the intake wrote for another kind, no check fact made before.
	if ruled && (lane.heldRow || head.anyBefore || len(head.laneHolds) > 0) {
		byCheck := lane.heldByCheck || head.anyBefore || slices.ContainsFunc(head.laneHolds, func(gap Gap) bool { return !gap.FromStatus })
		head.laneHolds = append(head.laneHolds, Gap{Reason: GapHeadBeforeActivation, FromStatus: !byCheck})
	}
	head.Missing = append(head.Missing, head.laneHolds...)
	head.laneHolds, head.anyBefore = nil, false
	if gap, ok := lane.gap(); ok {
		head.Missing = append(head.Missing, gap)
	}
	head.Generation = uint64(newest.seq)
	return head, nil
}

// headGaveUp reads, in one statement, the objects of head $2 of repository $1 whose repair gave up
// ('gave_up' rows) and the contexts of its receipts whose copy Dispatch has not applied ('receipt'
// rows, ci_receipt_uncovered), each with whether a commit status's receipts alone hold it. It reads
// only that head's rows of the record (TestTheReadOfOneHeadsGiveUpsReadsOnlyThatHeadsRows).
const headGaveUp = `select 'gave_up', kind, object_id, object_name, suite_id, false from (
		select distinct kind, object_id, object_name, suite_id from ci_repair_needs
		where lower(repo) = lower($1) and head_sha = $2 and gave_up_at <= now()) given
	union all
	select 'receipt', '', 0, context, 0, bool_and(kind = '` + contracts.GithubStatusKind + `') from ci_receipt_uncovered
		where repo = lower($1) and head_sha = $2 group by context
	order by 1, 2, 3, 4`

// readGaveUp adds a GapRepairGaveUp gap for each object of the head whose repair gave up: a status
// context touches its own name; a run its own name where the head holds it named, else its suite's
// names; any other object its suite's names, or every name where it names no suite. It adds a
// GapCICopyNotApplied gap for each context of a receipt whose copy Dispatch has not applied: a
// receipt without a name cannot say which required check it may change, so it touches every name;
// a context whose every such receipt is a commit status's holds only that status (Gap.FromStatus),
// and Statuses serves no status of it until the receipt is answered.
func (h *Head) readGaveUp(ctx context.Context, q store.Queryer, repo, sha string, held []runRow) error {
	rows, err := q.Query(ctx, headGaveUp, repo, sha)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var source, kind, name string
		var id, suite int64
		var statusReceipt bool
		if err := rows.Scan(&source, &kind, &id, &name, &suite, &statusReceipt); err != nil {
			return err
		}
		if source == "receipt" {
			h.Missing = append(h.Missing, Gap{Name: name, Reason: GapCICopyNotApplied, FromStatus: statusReceipt})
			if name != "" {
				h.Statuses = slices.DeleteFunc(h.Statuses, func(status cievidence.Status) bool { return status.Context == name })
			}
			continue
		}
		gap := Gap{SuiteID: suite, Name: name, Reason: GapRepairGaveUp, FromStatus: kind == contracts.GithubStatusKind}
		if kind == contracts.GithubCheckRun {
			if i := slices.IndexFunc(held, func(r runRow) bool { return r.ID == id && !r.Stub && r.Name != "" }); i >= 0 {
				gap.SuiteID, gap.Name = held[i].CheckSuiteID, held[i].Name
			}
		}
		h.Missing = append(h.Missing, gap)
	}
	return rows.Err()
}

// readSuites reads the suites of the head, their attempts and its runs' placements, and adds the
// suites' gaps (Read). named are the suite ids its named runs name, sorted. Where ruled, a suite
// whose GitHub created_at (its row's, else runSuites', its runs' deliveries') is not after cutoff,
// and a suite whose newest attempt of a run started at no time after cutoff, gets a
// GapBeforeActivation gap. It answers each held suite's created_at.
func (h *Head) readSuites(ctx context.Context, q store.Queryer, repo, sha string, named, runIDs []int64, newest *position,
	cutoff time.Time, ruled bool, runSuites map[int64]*time.Time) (map[int64]*time.Time, error) {
	suites, err := collect(ctx, q, headSuites, func(r *heldSuite) []any { return r.scanTargets() }, repo, sha, named)
	if err != nil {
		return nil, err
	}
	created := make(map[int64]*time.Time, len(suites))
	ids := slices.Clone(named)
	for i := range suites {
		ids = append(ids, suites[i].ID)
	}
	slices.Sort(ids)
	attempts, err := collect(ctx, q, suiteAttempts, func(r *attemptRow) []any { return r.scanTargets() }, slices.Compact(ids))
	if err != nil {
		return nil, err
	}
	if h.Placed, err = placements(ctx, q, runIDs); err != nil {
		return nil, err
	}
	bySuite := map[int64][]attemptRow{}
	for _, a := range attempts {
		h.Known = true
		newest.see(a.StreamEpoch, a.StreamSeq)
		bySuite[a.CheckSuiteID] = append(bySuite[a.CheckSuiteID], a)
	}
	stored := map[int64]bool{}
	var marks []Gap
	for i := range suites {
		r := &suites[i]
		if r.Stub {
			// A stub suite reads as a suite the record lacks; a gone one touches its names.
			if r.Gone {
				marks = append(marks, Gap{SuiteID: r.ID, Reason: GapGone})
			}
			continue
		}
		h.Known = true
		stored[r.ID] = true
		source := r.CreatedAt
		if source == nil {
			source = runSuites[r.ID]
		}
		created[r.ID] = source
		newest.see(r.StreamEpoch, r.StreamSeq)
		if ruled && (!madeAfter(source, cutoff) || !newestAttemptsAfter(bySuite[r.ID], cutoff)) {
			h.laneHolds = append(h.laneHolds, Gap{SuiteID: r.ID, Reason: GapBeforeActivation})
			h.anyBefore = true
		}
		if r.BodyOmitted {
			marks = append(marks, Gap{SuiteID: r.ID, Reason: GapBodyOmitted})
		}
		if r.Gone {
			marks = append(marks, Gap{SuiteID: r.ID, Reason: GapGone})
		}
		if r.Status != "" {
			suite := r.suite(bySuite[r.ID])
			suite.Current, suite.Short = r.current, r.short
			h.Suites = append(h.Suites, suite)
		}
	}
	for _, id := range named {
		if stored[id] {
			continue
		}
		reason := GapSuiteRunning
		if attempts := bySuite[id]; len(attempts) > 0 && attempts[len(attempts)-1].Status == statusCompleted {
			reason = GapSuiteMissing
		}
		h.Missing = append(h.Missing, Gap{SuiteID: id, Reason: reason})
	}
	for _, s := range h.Suites {
		if strconv.FormatInt(s.AppID, 10) == contracts.GithubActionsAppID {
			reason, below := attemptsGap(s.Workflow)
			if below > 0 {
				held, err := heldBelow(ctx, q, s.Workflow.RunID, s.ID, below)
				if err != nil {
					return nil, err
				}
				if held {
					reason = ""
				}
			}
			if reason != "" {
				h.Missing = append(h.Missing, Gap{SuiteID: s.ID, Reason: reason})
			}
		}
		switch {
		case !s.Current:
			if s.canHold() || slices.Contains(named, s.ID) {
				h.Missing = append(h.Missing, Gap{SuiteID: s.ID, Reason: s.notCurrentReason()})
			}
		case s.Short:
			h.Missing = append(h.Missing, Gap{SuiteID: s.ID, Reason: GapSuiteShort})
		}
	}
	h.Missing = append(h.Missing, marks...)
	return created, nil
}

// newestAttemptsAfter reports whether the newest attempt of each workflow run among attempts (a
// suite's, oldest first) started after cutoff by its own run_started_at: an earlier attempt is
// superseded by a later one of its run.
func newestAttemptsAfter(attempts []attemptRow, cutoff time.Time) bool {
	newest := map[int64]attemptRow{}
	for _, a := range attempts {
		if held, ok := newest[a.RunID]; !ok || a.Attempt > held.Attempt {
			newest[a.RunID] = a
		}
	}
	for _, a := range newest {
		if !madeAfter(a.RunStartedAt, cutoff) {
			return false
		}
	}
	return true
}

// jobSources reads each workflow job of the runs $1 (ci_workflow_jobs, keyed by the check run's
// id) with the run_started_at of its own attempt (ci_workflow_runs at its run_id and run_attempt;
// null where the record holds no row of that attempt): a job never takes another attempt's start.
const jobSources = `select j.job_id, w.run_started_at from ci_workflow_jobs j
	left join ci_workflow_runs w on w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub
	where j.job_id = any($1)`

// readRunSources adds a GapBeforeActivation gap for each check-run name of the head no fact made
// after cutoff supersedes: each named run whose suite's GitHub created_at (the run's own delivery's
// check_suite.created_at, else the suite row's, suiteCreated) is not after cutoff, and each run
// whose workflow job's own attempt started at no time after cutoff. A name with a run made after,
// and whose job (if it has one) is too, is superseded.
func (h *Head) readRunSources(ctx context.Context, q store.Queryer, held []runRow, suiteCreated map[int64]*time.Time, cutoff time.Time) error {
	var ids []int64
	for _, r := range held {
		if !r.Stub && r.Status != "" {
			ids = append(ids, r.ID)
		}
	}
	jobStarted := map[int64]*time.Time{}
	rows, err := q.Query(ctx, jobSources, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var started *time.Time
		if err := rows.Scan(&id, &started); err != nil {
			rows.Close()
			return err
		}
		jobStarted[id] = started
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	after := map[string]bool{}
	before := map[string]Gap{}
	var order []string
	for _, r := range held {
		if r.Stub || r.Status == "" {
			continue
		}
		source := r.SuiteCreatedAt
		if source == nil {
			source = suiteCreated[r.CheckSuiteID]
		}
		made := madeAfter(source, cutoff)
		if started, ok := jobStarted[r.ID]; ok && !madeAfter(started, cutoff) {
			made = false
		}
		if !made {
			h.anyBefore = true
		}
		switch {
		case made:
			after[r.Name] = true
		case before[r.Name] == (Gap{}):
			before[r.Name] = Gap{SuiteID: r.CheckSuiteID, Name: r.Name, Reason: GapBeforeActivation}
			order = append(order, r.Name)
		}
	}
	for _, name := range order {
		if !after[name] {
			h.laneHolds = append(h.laneHolds, before[name])
		}
	}
	return nil
}

// canHold reports whether a suite that has not completed keeps the head from being whole while no
// stored run names it: GitHub Actions' suite, or one that names no App (contracts.GithubSuiteCanHold).
// GitHub makes every other App that may write checks a suite on every push, queued until that App
// adds a run, so such a suite with no run is no CI result of the head.
func (s Suite) canHold() bool {
	return s.AppID == 0 || contracts.GithubSuiteCanHold(strconv.FormatInt(s.AppID, 10))
}

// notCurrentReason is the gap of a held suite whose completion is not current: GapSuiteMissing
// where its newest workflow-run attempt is stored completed, so its completion is owed, else
// GapSuiteRunning.
func (s Suite) notCurrentReason() string {
	if w := s.Workflow; w != nil && len(w.Attempts) > 0 && w.Attempts[len(w.Attempts)-1].Completed {
		return GapSuiteMissing
	}
	return GapSuiteRunning
}

// attemptsGap is the gap of a GitHub Actions suite's attempts, "" where they are whole: none
// (GapNoWorkflowRun), or numbers that do not run from 1 without a hole (GapAttemptMissing). A run
// keeps its newest maxAttempts attempts, so a suite holding that many counts from its oldest. below
// is the suite's lowest attempt where its one hole is below it, 0 otherwise: those attempts may be
// another suite's (heldBelow).
func attemptsGap(w *Workflow) (reason string, below int) {
	if w == nil || len(w.Attempts) == 0 {
		return GapNoWorkflowRun, 0
	}
	first := w.Attempts[0].Number
	for i, attempt := range w.Attempts {
		if attempt.Number != first+i {
			return GapAttemptMissing, 0
		}
	}
	if first != 1 && len(w.Attempts) < maxAttempts {
		return GapAttemptMissing, first
	}
	return "", 0
}

// heldBelow reports whether the record holds each attempt of workflow run run below below under a
// suite other than suiteID: GitHub may give an attempt a suite of its own (V7-5 (c); unobserved:
// the re-runs read so far stay in one suite), and then
// the attempts below it are that run's, not a hole of this suite (plan D5). A hole no suite of the
// run holds stays a gap.
func heldBelow(ctx context.Context, q store.Queryer, run, suiteID int64, below int) (bool, error) {
	var held int
	if err := q.QueryRow(ctx, `select count(distinct run_attempt) from ci_workflow_runs
		where run_id = $1 and check_suite_id <> $2 and run_attempt < $3`, run, suiteID, below).Scan(&held); err != nil {
		return false, fmt.Errorf("read the attempts of workflow run %d below %d: %w", run, below, err)
	}
	return held == below-1, nil
}

// suite is the row as the reader serves it, with the attempts whose own check_suite_id is its id,
// sorted by number.
func (r *suiteRow) suite(attempts []attemptRow) Suite {
	s := Suite{
		ID: r.ID, AppID: r.AppID, AppSlug: r.AppSlug, Status: r.Status, Conclusion: r.Conclusion, HeadBranch: r.HeadBranch,
		LatestRuns: int(r.LatestRuns), NewestAttempt: 1, ListsPullRequest: r.ListsPullRequest, UpdatedAt: r.UpdatedAt.UTC(),
	}
	if r.CompletedAttempt != nil {
		s.CompletedAttempt = int(*r.CompletedAttempt)
	}
	if len(attempts) == 0 {
		return s
	}
	w := &Workflow{}
	for _, a := range attempts {
		number := int(a.Attempt)
		if n := len(w.Attempts); n > 0 && w.Attempts[n-1].Number == number {
			continue
		}
		w.Attempts = append(w.Attempts, Attempt{Number: number, StartedAt: utc(a.RunStartedAt), Completed: a.Status == statusCompleted})
	}
	w.Attempts = w.Attempts[max(len(w.Attempts)-maxAttempts, 0):]
	newest := attempts[len(attempts)-1]
	w.Path, w.Event, w.RunID = newest.Path, newest.Event, newest.RunID
	s.NewestAttempt, s.Workflow = int(newest.Attempt), w
	return s
}

// placements reads the attempt each of runIDs is placed in (runPlacements).
func placements(ctx context.Context, q store.Queryer, runIDs []int64) (map[int64]int, error) {
	placed := map[int64]int{}
	if len(runIDs) == 0 {
		return placed, nil
	}
	rows, err := q.Query(ctx, runPlacements, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var attempt int32
		if err := rows.Scan(&id, &attempt); err != nil {
			return nil, err
		}
		placed[id] = int(attempt)
	}
	return placed, rows.Err()
}

// collect reads every row query answers into T through targets.
func collect[T any](ctx context.Context, q store.Queryer, query string, targets func(*T) []any, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (T, error) {
		var r T
		return r, row.Scan(targets(&r)...)
	})
}

// position is the newest stream position Read has seen, epoch first.
type position struct{ epoch, seq int64 }

func (p *position) see(epoch, seq int64) {
	if !positionAfter(p.epoch, p.seq, epoch, seq) {
		p.epoch, p.seq = epoch, seq
	}
}

// goneGaps are the gaps of r, a gone run: one for each name of its suite the head holds, or one
// touching every name where the record knows no name or suite of it.
func (h Head) goneGaps(r runRow) []Gap {
	if r.Status == "" || r.CheckSuiteID == 0 {
		return []Gap{{Reason: GapGone}}
	}
	var names []string
	for _, run := range h.Runs {
		if run.CheckSuiteID == r.CheckSuiteID && !slices.Contains(names, run.Name) {
			names = append(names, run.Name)
		}
	}
	gaps := make([]Gap, 0, len(names))
	for _, name := range names {
		gaps = append(gaps, Gap{SuiteID: r.CheckSuiteID, Name: name, Reason: GapGone})
	}
	return gaps
}

// stubGoneGap is the gap of a gone stub of run id: its suite is the one the workflow run of its
// workflow job (job id = check-run id) names, so the gap touches that suite's names and every name
// the head does not hold; with no such job it touches every name.
func stubGoneGap(ctx context.Context, q store.Queryer, id int64) (Gap, error) {
	var suite int64
	err := q.QueryRow(ctx, `select w.check_suite_id from ci_workflow_jobs j
		join ci_workflow_runs w on w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub
		where j.job_id = $1`, id).Scan(&suite)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Gap{}, fmt.Errorf("read the suite of gone check run %d: %w", id, err)
	}
	return Gap{SuiteID: suite, Reason: GapGone}, nil
}

// RecordParkedRead records a repair answer the intake parked, msg, as a read of the object it
// names, so it counts as a read for the repair's wait (plan D6, D7): the object's read_at (the
// answer's read time, or the message's publish time where it names none), read_status 0 and
// read_phase, on its row, or on a stub where the record lacks it, whose position and claim are the
// message's: a check run or a check suite by its id, a workflow run's attempt by the run's id and
// the answer's attempt (the newest attempt held where the answer names none, attempt 0's stub where
// it holds none), and a status context, by its repository, commit and context, where the record
// holds it. A newer read already recorded stays. It writes nothing for a replay, which reads
// nothing, or for a kind with no table in this build.
func RecordParkedRead(ctx context.Context, tx pgx.Tx, msg Message) error {
	r := msg.Repair
	if r == nil || !r.IsRead() || (r.ObjectID <= 0 && r.Kind != contracts.GithubStatusKind) {
		return nil
	}
	readAt := r.ReadAt
	if readAt.IsZero() {
		readAt = msg.PublishedAt
	}
	// $1 object id, $2 repo, $3 head, $4 publish time, $5 read time, $6 phase, $7 and $8 the message's
	// position, $9 its claim, and for a workflow run $10 the attempt.
	args := []any{r.ObjectID, clean(r.Repo), clean(r.HeadSHA), msg.PublishedAt, readAt, nullText(clean(r.Phase)),
		int64(msg.StreamSeq), msg.StreamEpoch, clean(msg.ID)}
	var statement string
	switch r.Kind {
	case contracts.GithubCheckRun:
		statement = `insert into ci_check_runs (check_run_id, repo, head_sha, stub, first_stored_at, last_message_at,
				read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, $2, $3, true, $4, $4, $5, 0, $6, $7, $8, $9)
			on conflict (check_run_id) do update set read_at = excluded.read_at, read_status = 0, read_phase = excluded.read_phase
			where ci_check_runs.read_at is null or ci_check_runs.read_at <= excluded.read_at`
	case contracts.GithubCheckSuite:
		statement = `insert into ci_check_suites (check_suite_id, repo, head_sha, stub, first_stored_at, last_message_at,
				read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, $2, $3, true, $4, $4, $5, 0, $6, $7, $8, $9)
			on conflict (check_suite_id) do update set read_at = excluded.read_at, read_status = 0, read_phase = excluded.read_phase
			where ci_check_suites.read_at is null or ci_check_suites.read_at <= excluded.read_at`
	case contracts.GithubWorkflowRun:
		statement = `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, stub, first_stored_at, last_message_at,
				read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, coalesce(nullif($10::integer, 0),
				(select max(run_attempt) from ci_workflow_runs where run_id = $1 and not stub), 0),
				$2, $3, true, $4, $4, $5, 0, $6, $7, $8, $9)
			on conflict (run_id, run_attempt) do update set read_at = excluded.read_at, read_status = 0,
				read_phase = excluded.read_phase
			where ci_workflow_runs.read_at is null or ci_workflow_runs.read_at <= excluded.read_at`
		args = append(args, r.Attempt)
	case contracts.GithubStatusKind:
		statement = `update ci_commit_statuses set read_at = $1, read_status = 0, read_phase = $2
			where lower(repo) = lower($3) and head_sha = $4 and context = $5 and (read_at is null or read_at <= $1)`
		args = []any{readAt, nullText(clean(r.Phase)), clean(r.Repo), clean(r.HeadSHA), clean(r.ObjectName)}
	default:
		return nil
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return fmt.Errorf("cievents: record the parked read of %s %d: %w", r.Kind, r.ObjectID, err)
	}
	return nil
}
