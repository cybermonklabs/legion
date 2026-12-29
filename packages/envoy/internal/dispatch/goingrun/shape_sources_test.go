package goingrun

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const everyRowOfARun = `
	select step.target_project_keys as projects from going_run_steps step where step.run_id = $1
	union all select frame.target_project_keys from going_run_events frame where frame.run_id = $1
	union all select plan.target_project_keys from going_plans plan where plan.run_id = $1
	union all select row.target_project_keys from going_plan_rows row where row.run_id = $1
	union all select landing.target_project_keys from going_plan_landings landing where landing.run_id = $1`

func storeWholeRun(t *testing.T, pool *store.Pool, login string, shape int, state string) string {
	t.Helper()
	run := createTestRun(t, pool, login)
	execTest(t, pool, `update going_runs set shape = $2 where id = $1`, run.ID, shape)
	claimed := claimTestRun(t, pool, login, run.ID)
	if _, err := Step(t.Context(), pool, run.ID, claimed.LeaseToken, NewStep{Number: 1, Kind: "model", Body: json.RawMessage(`{"text":"pelicans"}`),
		Frames: []Frame{{Name: "reply", Data: []byte(`{"text":"pelicans"}`)}}}); err != nil {
		t.Fatal(err)
	}
	execTest(t, pool, `insert into going_plans (run_id, plan, step, state, summary, version, proposal) values ($1, 1, 1, 'waiting', 'a plan', 'v', '{}')`, run.ID)
	execTest(t, pool, `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown) values ($1, 1, 1, '{}', '{}', 'waiting', '{}')`, run.ID)
	execTest(t, pool, `insert into going_plan_landings (run_id, plan, row, step, call, answer) values ($1, 1, 1, 1, 1, '{}')`, run.ID)
	execTest(t, pool, `update going_runs set state = $2, lease_token = null, lease_owner = null, lease_ends_at = null where id = $1`, run.ID, state)
	return run.ID
}

func requireProjectsOfEachRow(t *testing.T, pool *store.Pool, what, run string, want []string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), everyRowOfARun, run)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil || len(stored) < 5 {
		t.Fatalf("%s: read %d rows, %v; want one of each table", what, len(stored), err)
	}
	for _, projects := range stored {
		if !slices.Equal(projects, want) || (projects == nil) != (want == nil) {
			t.Errorf("%s: its rows name the projects %#v, want %#v for each", what, stored, want)
			return
		}
	}
}

// TestANewRunSaysThatItsSourcesAreNoted: the keys of what a run stores rest on its shape. The control is a run of the shape
// before, whose rows get none.
func TestANewRunSaysThatItsSourcesAreNoted(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	requireProjectsOfEachRow(t, pool, "a new run", storeWholeRun(t, pool, "alice", Shape, "done"), []string{})
	requireProjectsOfEachRow(t, pool, "control: a run from before", storeWholeRun(t, pool, "bob", store.GoingRunShapeWithSources-1, "done"), nil)
}

// TestRunsWithoutSourcesAreClosedOnceTheyHaveEnded: the statement refuses while one of them is in progress, then closes each
// of their rows, leaves a new run's rows as they are, and does nothing when it runs again.
func TestRunsWithoutSourcesAreClosedOnceTheyHaveEnded(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	old := storeWholeRun(t, pool, "alice", 1, "done")
	waiting := storeWholeRun(t, pool, "bob", 1, "waiting")
	fresh := storeWholeRun(t, pool, "carol", Shape, "done")
	if _, err := pool.Exec(t.Context(), CloseRunsWithoutSources); err == nil || !strings.Contains(err.Error(), "still in progress") {
		t.Fatalf("with a run in progress the statement answers %v, want a refusal", err)
	}
	requireProjectsOfEachRow(t, pool, "the ended run after the refusal", old, nil)

	execTest(t, pool, `update going_runs set state = 'stopped' where id = $1`, waiting)
	for range 2 {
		execTest(t, pool, CloseRunsWithoutSources)
		requireProjectsOfEachRow(t, pool, "the ended run", old, []string{store.NobodyTarget})
		requireProjectsOfEachRow(t, pool, "the run that waited", waiting, []string{store.NobodyTarget})
		requireProjectsOfEachRow(t, pool, "the new run", fresh, []string{})
	}
}
