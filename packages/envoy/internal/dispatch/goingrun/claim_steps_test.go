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
	}
	if len(numbers) != 4 || numbers[2] != 3 || numbers[3] != 7 {
		t.Errorf("a claim of steps gives steps %v, want 1, 2, 3 and the landed change's 7", numbers)
	}

}
