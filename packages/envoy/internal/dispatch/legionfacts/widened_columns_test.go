package legionfacts

import (
	"maps"
	"slices"
	"testing"
	"time"
)

func TestTheFirstPassOfANewBuildFillsTheWidenedColumns(t *testing.T) {
	run := newConsumer(t, 3)
	project := run.fixture.Project
	planned := run.fixture.PhaseWork[0]
	writePlan(t, run, ownerPlan(run, planned, 1, "implementer", "reviewer", "acceptance:owner"), run.at.Add(-time.Hour))
	implementing := planStep(run, planned, 1, "implementer")
	implementing.StartedAt = new(run.at.Add(-time.Hour))
	writeRun(t, run, implementing, run.at.Add(-time.Hour))
	run.pass(t)
	full, filings := run.rows(t), run.filings(t)
	if len(filings) == 0 {
		t.Fatal("the first pass stored no filing, so this check has nothing to refill")
	}
	if full[planned].PlanTuples == 0 || full[planned].RunTuples == 0 {
		t.Fatalf("the first pass stored %s, which ran a plan and a run, with %d tuples of its plan and %d of its run, so this check has no count to refill",
			planned, full[planned].PlanTuples, full[planned].RunTuples)
	}

	run.exec(t, "put every widened column back to its default, as the earlier release left it", `
		update issue_facts set backlog_or_icebox_hours = 0, queued_hours = 0, started_at = null,
			merged_at = null, bars = '{}', idle_by_role = '{}', slot_wait_hours = 0, sent_back = false,
			implementing_after_first_review = 0, testing_after_first_review = 0, children = 0, repo = null,
			plan_tuples = 0, run_tuples = 0
	`)
	run.exec(t, "empty the filings, which the earlier release never wrote", `delete from issue_filings`)

	run.at = run.at.Add(time.Minute)
	if changed := run.pass(t); len(changed) != 0 {
		t.Errorf("a pass under the recorded build with no input moving changed %d rows, want none: %v", len(changed), changed)
	}
	held := run.rows(t)
	emptied := 0
	for _, row := range held {
		if len(row.Bars) == 0 {
			emptied++
		}
	}
	if emptied != len(full) {
		t.Errorf("a pass under the recorded build with no input moving refilled %d of %d rows", len(full)-emptied, len(full))
	}
	if left := run.filings(t); len(left) != 0 {
		t.Errorf("a pass under the recorded build stored %d filings, want none: no feed named them", len(left))
	}

	run.at = run.at.Add(time.Minute)
	run.restart()

	run.exec(t, "record another build against the project", `
		update issue_facts_computed set computed_build = $1 where project_key = $2
	`, otherBuild, project)
	run.pass(t)
	filled, refiled := run.rows(t), run.filings(t)
	values := 0
	for _, key := range slices.Sorted(maps.Keys(full)) {
		want, got := full[key], filled[key]
		want.UpdatedAt = got.UpdatedAt
		if difference := rowDifference(got, want); difference != "" {
			t.Errorf("%s after the new build's pass: %s", key, difference)
		}
		values += 14
	}
	if len(refiled) != len(filings) {
		t.Errorf("the new build's pass stored %d filings, want the %d the first pass stored", len(refiled), len(filings))
	}
	for key, want := range filings {
		if !sameFiling(refiled[key], want) {
			t.Errorf("%s is stored as %s after the new build's pass, want %s", key, showFiling(refiled[key]), showFiling(want))
		}
	}
	t.Logf("%s: %d rows, %d of them left at the defaults by the pass under the recorded build; the pass of a process of another build refilled the %d widened values of every row, %s's counts of %d tuples of its plan and %d of its run among them, and %d filings",
		project, len(full), emptied, values, planned, filled[planned].PlanTuples, filled[planned].RunTuples, len(refiled))
}
