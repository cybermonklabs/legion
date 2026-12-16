package cancel

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RunRecord is one run of an entry's workflow on a merge queue branch as a workflow_run envelope
// names it, which the intake hands to RecordRun.
type RunRecord struct {
	// Repo and Workflow are the entry's.
	Repo, Workflow string
	ID             int64
	Attempt        int
	// Event is the run's trigger event, HeadBranch its gh-readonly-queue branch with no
	// refs/heads/, and HeadSHA its head commit.
	Event, HeadBranch, HeadSHA string
	Status                     string
	// UpdatedAt is GitHub's updated_at of the run as the envelope names it.
	UpdatedAt time.Time
}

// recordRun writes a run's row unless the row holds a newer state: a later attempt, a later
// updated_at within one attempt, or, at one updated_at, completed over a status that is not.
const recordRun = `
	insert into merge_group_cancel_runs (repo, workflow, run_id, run_attempt, event, head_branch, head_sha, status, updated_at, received_at)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	on conflict (repo, workflow, run_id) do update
	set run_attempt = excluded.run_attempt, event = excluded.event, head_branch = excluded.head_branch,
		head_sha = excluded.head_sha, status = excluded.status, updated_at = excluded.updated_at,
		received_at = excluded.received_at
	where (excluded.run_attempt, excluded.updated_at, excluded.status = 'completed')
		> (merge_group_cancel_runs.run_attempt, merge_group_cancel_runs.updated_at, merge_group_cancel_runs.status = 'completed')`

// RecordRun writes run, received at receivedAt, as its run's row where the row holds no newer
// state of the run, and answers whether it wrote. The row only chooses which runs the worker
// reads from GitHub by their IDs, so a run whose row is wrong, or that has none, costs at most a
// read or the worker's cancel of it, which CI's own act makes then.
func RecordRun(ctx context.Context, db DB, run RunRecord, receivedAt time.Time) (bool, error) {
	tag, err := db.Exec(ctx, recordRun, run.Repo, run.Workflow, run.ID, run.Attempt, run.Event, run.HeadBranch, run.HeadSHA,
		run.Status, run.UpdatedAt, receivedAt)
	if err != nil {
		return false, fmt.Errorf("record run %d of %s (%s) for the merge-group cancel: %w", run.ID, run.Repo, run.Workflow, err)
	}
	return tag.RowsAffected() > 0, nil
}

// storedRun is a run's row as the worker reads it.
type storedRun struct {
	id     int64
	status string
}

// The worker's reads of the rows of one entry ($1, $2). askingRows are the merge_group runs of a
// branch and head ($3, $4); headRows the merge_group and workflow_dispatch runs of a branch and
// head; groupRows the unfinished merge_group and workflow_dispatch runs whose branch holds the
// segment $3, `/pr-<number>-`, of one pull request's queue groups.
const (
	askingRows = `select run_id, status from merge_group_cancel_runs
		where repo = $1 and workflow = $2 and head_branch = $3 and head_sha = $4 and event = 'merge_group'
		order by run_id`
	headRows = `select run_id, status from merge_group_cancel_runs
		where repo = $1 and workflow = $2 and head_branch = $3 and head_sha = $4 and event in ('merge_group', 'workflow_dispatch')
		order by run_id`
	groupRows = `select run_id, status from merge_group_cancel_runs
		where repo = $1 and workflow = $2 and strpos(head_branch, $3) > 0 and status <> 'completed'
			and event in ('merge_group', 'workflow_dispatch')
		order by run_id`
)

// readStoredRuns answers the rows sql selects, by run.
func readStoredRuns(ctx context.Context, db DB, sql string, args ...any) ([]storedRun, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read the merge-group cancel's stored runs: %w", err)
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRun, error) {
		var run storedRun
		return run, row.Scan(&run.id, &run.status)
	})
	if err != nil {
		return nil, fmt.Errorf("read the merge-group cancel's stored runs: %w", err)
	}
	return runs, nil
}

// unfinished is the id of each of runs whose row does not hold it completed.
func unfinished(runs []storedRun) []int64 {
	var ids []int64
	for _, run := range runs {
		if run.status != "completed" {
			ids = append(ids, run.id)
		}
	}
	return ids
}

// storedIDs is the id of each of runs.
func storedIDs(runs []storedRun) []int64 {
	out := make([]int64, len(runs))
	for i, run := range runs {
		out[i] = run.id
	}
	return out
}

// groupSegment is the segment `/pr-<number>-` of the queue branches of the pull request whose
// group branch is branch, read from its last such segment, and false where branch holds none. A
// branch mergegroupcancel takes as one of that pull request's groups holds the segment, so the
// rows that hold it are every run its decision may cancel, and perhaps a few more.
func groupSegment(branch string) (string, bool) {
	i := strings.LastIndex(branch, "/pr-")
	if i < 0 {
		return "", false
	}
	number, _, ok := strings.Cut(branch[i+len("/pr-"):], "-")
	if !ok || number == "" || strings.Trim(number, "0123456789") != "" {
		return "", false
	}
	return "/pr-" + number + "-", true
}
