package cievents

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoredRuns is what WorkflowRunsAt answers: every attempt the record holds of one workflow's runs
// that one event started at a head, in (run, attempt) order, and whether they are whole. Why names
// the first reason they are not, and is empty where they are.
//
// HeldByFirstReceipts is true where the runs would be whole but for uncovered workflow_run receipts
// at the head that are each a first receipt with no accepted copy (copy_seq 0): a receipt the listener
// stored before it published the copy. Such a receipt holds the runs as main's receipt holds them at
// the same position of the receipt stream, and it can stay where the listener ended between its two
// receipts (20270101091002_ci_receipt_copy_proof names the ends of its hold). Generation is then the
// head's evidence generation (ci_head_evidence) in the same snapshot, which each applied receipt or
// copy that changes the head raises (MarkOwed): a reader that reads GitHub for such runs can keep that
// answer while the generation stands, so such a receipt costs it one read.
type StoredRuns struct {
	Attempts            []StoredAttempt
	Whole               bool
	Why                 string
	HeldByFirstReceipts bool
	Generation          int64
}

// StoredAttempt is one workflow-run attempt as the record holds it (ci_workflow_runs). Status and
// Conclusion are GitHub's, Conclusion empty until the attempt completes; RunStartedAt is nil where
// no message gave the attempt a start.
type StoredAttempt struct {
	RunID                          int64
	Attempt                        int
	HeadBranch, Status, Conclusion string
	RunStartedAt                   *time.Time
	UpdatedAt                      time.Time
}

const (
	whyLaneNotServing    = "lane_not_serving"
	whyNoRun             = "no_run"
	whyStub              = "stub"
	whyNoStatus          = "no_status"
	whyNoUpdatedAt       = "no_updated_at"
	whyNoConclusion      = "no_conclusion"
	whyAttemptUnfinished = "attempt_unfinished"
	whyJobWithoutRun     = "job_without_run"
	whyRepairOwed        = "repair_owed"
	whyStaleUnfinished   = "stale_unfinished"
)

const (
	repairOwed = 1 + iota
	repairGaveUp
)

type storedRow struct {
	StoredAttempt
	updatedAt         *time.Time
	stub, gone, fresh bool
}

func (r *storedRow) scanTargets() []any {
	return []any{&r.RunID, &r.Attempt, &r.HeadBranch, &r.Status, &r.Conclusion, &r.RunStartedAt, &r.updatedAt,
		&r.stub, &r.gone, &r.fresh}
}

type owedAtHead struct {
	uncovered, jobWithoutRun, serving bool
	repair                            int
	// uncoveredPastFirst is uncovered without first receipts that name no accepted copy, and
	// generation the head's evidence generation (StoredRuns.HeldByFirstReceipts).
	uncoveredPastFirst bool
	generation         int64
}

const workflowRunsAtRows = `select w.run_id, w.run_attempt, w.head_branch, coalesce(w.status, ''), w.conclusion, w.run_started_at,
		w.updated_at, w.stub, w.gone,
		greatest(w.last_delivery_at, w.ok_read_at, w.first_stored_at, (select max(j.last_delivery_at) from ci_workflow_jobs j
			where lower(j.repo) = lower(w.repo) and j.head_sha = w.head_sha and j.run_id = w.run_id and j.run_attempt = w.run_attempt))
			> now() - interval '30 minutes'
	from ci_workflow_runs w
	where lower(w.repo) = lower($1) and w.head_sha = $2 and (w.path = $3 and w.event = $4 or w.stub and not exists (
		select 1 from ci_workflow_runs o where o.run_id = w.run_id and not o.stub and (o.path is distinct from $3 or o.event is distinct from $4)))
	order by w.run_id, w.run_attempt`

const workflowRunsAtOwed = `select
	exists (select 1 from ci_receipt_uncovered where repo = lower($1) and head_sha = $2 and kind = 'workflow_run'),
	exists (select 1 from ci_workflow_jobs j where lower(j.repo) = lower($1) and j.head_sha = $2
		and not exists (select 1 from ci_workflow_runs w where w.run_id = j.run_id and w.run_attempt = j.run_attempt)),
	(select coalesce(max(case when gave_up_at <= now() then 2 when need <> 9 then 1 else 0 end), 0)
		from ci_repair_needs where lower(repo) = lower($1) and head_sha = $2 and kind = 'workflow_run'),
	exists (select 1 from ci_receipt_uncovered where repo = lower($1) and head_sha = $2 and kind = 'workflow_run'
		and coalesce(copy_seq, 1) <> 0),
	(select coalesce(max(generation), 0) from ci_head_evidence where repo = lower($1) and head_sha = $2),
	` + ServingSelect

// WorkflowRunsAt reads from ci_workflow_runs the attempts of the runs of the workflow file path
// (such as .github/workflows/ci.yaml) that event started at sha in repo (owner/name, any case). A
// stub of a run the record holds no attempt of under another path or event is read with them.
//
// The answer is whole unless one of these holds, checked in this order, the first naming Why:
//
//   - the lane's own gap: no activation (GapLaneNotActive) or a suspension (GapLaneSuspended);
//   - the lane does not serve (lane_not_serving): ci_lane_serving, the selection by which Dispatch
//     takes CI events as complete, is false;
//   - the lane rules the head and the head is held after the activation (GapHeadBeforeActivation);
//   - no row is held (no_run): an empty answer is unknown, never no runs;
//   - a stub (stub) or a gone attempt (GapGone);
//   - a run's attempts do not run from 1 without a hole, or from the oldest of exactly the 100 a
//     run keeps (GapAttemptMissing);
//   - the lane rules the head and a run's newest attempt has no start more than 5 minutes after
//     the activation (GapBeforeActivation);
//   - an attempt with no status (no_status) or no update time (no_updated_at);
//   - a completed attempt with no conclusion (no_conclusion);
//   - an attempt that is not its run's newest and is not completed (attempt_unfinished): GitHub
//     starts a re-run only once the attempt before it completed;
//   - an uncovered workflow_run receipt at the head (GapCICopyNotApplied), a first receipt with no
//     accepted copy too (StoredRuns.HeldByFirstReceipts);
//   - a job at the head of an attempt the record holds no row of under any path or event
//     (job_without_run);
//   - a workflow-run repair at the head that gave up (GapRepairGaveUp), or one owed other than need
//     9 (repair_owed): need 9 lists every open run at a pull request or merge-group head, which
//     stale_unfinished covers;
//   - a run's newest attempt is not completed and nothing the record holds of it (the attempt's
//     deliveries, its last 200 read, its first store, its jobs' deliveries) is newer than 30
//     minutes by the database's clock (stale_unfinished).
//
// Its statements share one snapshot, as ReadHeads' do: its own where q is a store.Pool, and
// otherwise the caller's transaction, which must be REPEATABLE READ or SERIALIZABLE.
func WorkflowRunsAt(ctx context.Context, q store.Queryer, repo, sha, path, event string) (StoredRuns, error) {
	pool, opens := q.(snapshots)
	if !opens {
		return workflowRunsAt(ctx, q, repo, sha, path, event)
	}
	var stored StoredRuns
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		stored, err = workflowRunsAt(ctx, tx, repo, sha, path, event)
		return err
	})
	return stored, err
}

func workflowRunsAt(ctx context.Context, q store.Queryer, repo, sha, path, event string) (StoredRuns, error) {
	lanes, err := lanesOf(ctx, q, askHeads([]HeadRef{{Repo: repo, SHA: sha}}))
	if err != nil {
		return StoredRuns{}, fmt.Errorf("cievents: read the lane's state at %s@%s: %w", repo, sha, err)
	}
	if isolation := lanes[0].isolation; isolation != "repeatable read" && isolation != "serializable" {
		return StoredRuns{}, fmt.Errorf("cievents: read the workflow runs at %s@%s: its statements need one snapshot, and the transaction is %s", repo, sha, isolation)
	}
	rows, err := collect(ctx, q, workflowRunsAtRows, (*storedRow).scanTargets, repo, sha, path, event)
	if err != nil {
		return StoredRuns{}, fmt.Errorf("cievents: read the workflow runs at %s@%s: %w", repo, sha, err)
	}
	var owed owedAtHead
	if err := q.QueryRow(ctx, workflowRunsAtOwed, repo, sha).Scan(&owed.uncovered, &owed.jobWithoutRun, &owed.repair,
		&owed.uncoveredPastFirst, &owed.generation, &owed.serving); err != nil {
		return StoredRuns{}, fmt.Errorf("cievents: read the owed workflow runs at %s@%s: %w", repo, sha, err)
	}
	var stored StoredRuns
	for i, row := range rows {
		if row.updatedAt != nil {
			rows[i].UpdatedAt = *row.updatedAt
		}
		if !row.stub {
			stored.Attempts = append(stored.Attempts, rows[i].StoredAttempt)
		}
	}
	stored.Why = notWholeBecause(lanes[0], rows, owed)
	stored.Whole = stored.Why == ""
	if stored.Why == GapCICopyNotApplied && !owed.uncoveredPastFirst {
		past := owed
		past.uncovered = false
		if notWholeBecause(lanes[0], rows, past) == "" {
			stored.HeldByFirstReceipts, stored.Generation = true, owed.generation
		}
	}
	return stored, nil
}

func notWholeBecause(lane laneState, rows []storedRow, owed owedAtHead) string {
	if gap, ok := lane.gap(); ok {
		return gap.Reason
	}
	if !owed.serving {
		return whyLaneNotServing
	}
	cutoff, ruled := lane.cutoff()
	switch {
	case ruled && lane.heldRow:
		return GapHeadBeforeActivation
	case len(rows) == 0:
		return whyNoRun
	}
	for _, row := range rows {
		switch {
		case row.stub:
			return whyStub
		case row.gone:
			return GapGone
		}
	}
	runs := attemptsByRun(rows)
	for _, attempts := range runs {
		oldest := attempts[0].Attempt
		if oldest != 1 && len(attempts) != maxAttempts {
			return GapAttemptMissing
		}
		for i, attempt := range attempts {
			if attempt.Attempt != oldest+i {
				return GapAttemptMissing
			}
		}
	}
	for _, attempts := range runs {
		if ruled && !madeAfter(attempts[len(attempts)-1].RunStartedAt, cutoff) {
			return GapBeforeActivation
		}
	}
	for _, row := range rows {
		switch {
		case row.Status == "":
			return whyNoStatus
		case row.updatedAt == nil:
			return whyNoUpdatedAt
		}
	}
	for _, row := range rows {
		if row.Status == "completed" && row.Conclusion == "" {
			return whyNoConclusion
		}
	}
	for _, attempts := range runs {
		for _, earlier := range attempts[:len(attempts)-1] {
			if earlier.Status != "completed" {
				return whyAttemptUnfinished
			}
		}
	}
	switch {
	case owed.uncovered:
		return GapCICopyNotApplied
	case owed.jobWithoutRun:
		return whyJobWithoutRun
	case owed.repair == repairGaveUp:
		return GapRepairGaveUp
	case owed.repair == repairOwed:
		return whyRepairOwed
	}
	for _, attempts := range runs {
		if newest := attempts[len(attempts)-1]; newest.Status != "completed" && !newest.fresh {
			return whyStaleUnfinished
		}
	}
	return ""
}

func attemptsByRun(rows []storedRow) [][]storedRow {
	var runs [][]storedRow
	for i, row := range rows {
		if i == 0 || row.RunID != rows[i-1].RunID {
			runs = append(runs, nil)
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], row)
	}
	return runs
}
