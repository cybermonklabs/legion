package cancel_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storedRun is a row of merge_group_cancel_runs as these tests read it.
type storedRun struct {
	Attempt               int
	Event, Status         string
	UpdatedAt, ReceivedAt time.Time
}

// storedRuns is every row of acme/widgets' ci.yaml in merge_group_cancel_runs, by run.
func storedRuns(t *testing.T, pool *store.Pool) map[int64]storedRun {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select run_id, run_attempt, event, status, updated_at, received_at
		from merge_group_cancel_runs where repo = $1 and workflow = $2`, testRepo, testWorkflow)
	if err != nil {
		t.Fatalf("read the stored runs: %v", err)
	}
	defer rows.Close()
	runs := map[int64]storedRun{}
	for rows.Next() {
		var id int64
		var run storedRun
		if err := rows.Scan(&id, &run.Attempt, &run.Event, &run.Status, &run.UpdatedAt, &run.ReceivedAt); err != nil {
			t.Fatalf("read the stored runs: %v", err)
		}
		run.UpdatedAt, run.ReceivedAt = run.UpdatedAt.UTC(), run.ReceivedAt.UTC()
		runs[id] = run
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored runs: %v", err)
	}
	return runs
}

// A run's row holds what the newest of its workflow_run envelopes named, whatever order they
// arrive in: a later attempt over an earlier one, a later updated_at over an earlier one within
// an attempt, and completed over an unfinished status at one updated_at, since a run attempt that
// completed does not run again. An envelope older than the row writes nothing.
func TestRecordRunKeepsEachRunsNewestState(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	run := func(attempt int, status string, updated int) cancel.RunRecord {
		return cancel.RunRecord{
			Repo: testRepo, Workflow: testWorkflow, ID: 4100, Attempt: attempt, Event: "merge_group",
			HeadBranch: branchOf(7, 1), HeadSHA: sha(4100), Status: status, UpdatedAt: at(updated),
		}
	}
	for _, step := range []struct {
		name     string
		record   cancel.RunRecord
		received int
		wrote    bool
		want     storedRun
	}{
		{"the first envelope", run(1, "requested", 1), 101, true, storedRun{1, "merge_group", "requested", at(1), at(101)}},
		{"a later status", run(1, "in_progress", 2), 102, true, storedRun{1, "merge_group", "in_progress", at(2), at(102)}},
		{"completed", run(1, "completed", 3), 103, true, storedRun{1, "merge_group", "completed", at(3), at(103)}},
		{"an earlier status delivered late", run(1, "in_progress", 2), 104, false, storedRun{1, "merge_group", "completed", at(3), at(103)}},
		{"an unfinished status of the same moment", run(1, "in_progress", 3), 105, false, storedRun{1, "merge_group", "completed", at(3), at(103)}},
		{"a re-run's first envelope", run(2, "requested", 4), 106, true, storedRun{2, "merge_group", "requested", at(4), at(106)}},
		{"completed at the moment of an unfinished status", run(2, "completed", 4), 107, true, storedRun{2, "merge_group", "completed", at(4), at(107)}},
		{"the earlier attempt's envelope after it", run(1, "completed", 5), 108, false, storedRun{2, "merge_group", "completed", at(4), at(107)}},
	} {
		wrote, err := cancel.RecordRun(ctx, pool, step.record, at(step.received))
		if err != nil {
			t.Fatalf("%s: record: %v", step.name, err)
		}
		got := storedRuns(t, pool)
		if wrote != step.wrote || len(got) != 1 || got[4100] != step.want {
			t.Fatalf("%s: wrote %t and the rows are %+v; want wrote %t and run 4100 alone at %+v", step.name, wrote, got, step.wrote, step.want)
		}
	}
}
