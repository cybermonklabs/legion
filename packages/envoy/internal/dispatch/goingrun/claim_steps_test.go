package goingrun

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAClaimOfStepsTakesARunWhoseHistoryIsTooLarge(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	large := func(login string) string {
		t.Helper()
		run := createTestRun(t, pool, login)
		execTest(t, pool, `insert into going_run_steps (run_id, step, kind, body, note)
			select $1::uuid, n, 'tool', jsonb_build_object('result', repeat('a', 1024 * 1024)), 'Read' from generate_series(1, 3) n`, run.ID)
		execTest(t, pool, `insert into going_plans (run_id, plan, state, step, summary, version, proposal) values ($1, 1, 'approved', 4, 's', 'v', '{}')`, run.ID)
		execTest(t, pool, `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown) values ($1, 1, 0, '{}', '{}', 'done', '{}')`, run.ID)
		execTest(t, pool, `insert into going_plan_landings (run_id, plan, row, step, call, answer) values ($1, 1, 0, 7, 1, '{}')`, run.ID)
		return run.ID
	}

	run := large("alice")
	claimed, err := ClaimSteps(ctx, pool, "planner", 0)
	if err != nil || claimed == nil || claimed.ID != run {
		t.Fatalf("a claim of steps = %+v, %v; want run %s", claimed, err, run)
	}
	var numbers []int
	for _, step := range claimed.History {
		numbers = append(numbers, step.Number)
		if step.Body != nil || step.Note != "" || step.Source != nil {
			t.Errorf("a claim of steps gives step %d with its content: %d bytes, note %q", step.Number, len(step.Body), step.Note)
		}
	}
	if len(numbers) != 4 || numbers[2] != 3 || numbers[3] != 7 {
		t.Errorf("a claim of steps gives steps %v, want 1, 2, 3 and the landed change's 7", numbers)
	}

	run = large("bob")
	claimed, err = Claim(ctx, pool, "agent", 0)
	if err != nil || claimed != nil {
		t.Fatalf("a claim with its history = %+v, %v; want no run, for the history is too large", claimed, err)
	}
	var state, reason string
	if err := pool.QueryRow(ctx, `select state, coalesce(stop_reason, '') from going_runs where id = $1`, run).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || reason != historyTooLarge {
		t.Fatalf("a claim with its history left the run %s %q, want failed %q", state, reason, historyTooLarge)
	}
}
