package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func beginFillsOf(t *testing.T, database *Store, tables ...string) {
	t.Helper()
	changeRow(t, database, `insert into key_fills (table_name, started_at) select unnest($1::text[]), now()`, tables)
}

// What a run stores says nothing of where it comes from until the server notes that on the run.
func TestWhatARunStoresWaitsUntilItsSourcesAreNoted(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"HOME", "READ"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	records := []string{"going_run_steps", "going_run_events", "going_plans", "going_plan_rows", "going_plan_landings"}
	store := func(shape int) string {
		t.Helper()
		var run string
		facts.Row(t, database.Pool, &run, `insert into going_runs (id, author_login, words, context, shape, state)
			values (gen_random_uuid(), 'carol', 'what is late?', '{"project":"HOME"}', $1, 'done') returning id::text`, shape)
		changeRow(t, database, `update going_runs set copied_project_keys = copied_project_keys || '{READ}' where id = $1`, run)
		changeRow(t, database, `insert into going_run_steps (run_id, step, kind, body, note) values ($1, 1, 'tool', '{}', '')`, run)
		changeRow(t, database, `insert into going_run_events (run_id, sequence, name, data) values ($1, 1, 'text', '{}')`, run)
		changeRow(t, database, `insert into going_plans (run_id, plan, step, state, summary, version, proposal) values ($1, 1, 1, 'waiting', '', '', '{}')`, run)
		changeRow(t, database, `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown) values ($1, 1, 0, '{}', '{}', 'waiting', '{}')`, run)
		changeRow(t, database, `insert into going_plan_landings (run_id, plan, row, step, call, answer) values ($1, 1, 0, 1, 1, '{}')`, run)
		return run
	}
	keysOf := func(run string) map[string][]string {
		t.Helper()
		held := map[string][]string{}
		for _, table := range append([]string{"going_runs"}, records...) {
			key := "run_id"
			if table == "going_runs" {
				key = "id"
			}
			var targets []string
			if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from `+table+` where `+key+` = $1`, run).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			held[table] = targets
		}
		return held
	}
	require := func(name, run string, want []string) {
		t.Helper()
		held := keysOf(run)
		if !slices.Equal(held["going_runs"], []string{"HOME", "READ"}) {
			t.Errorf("%s: the run itself belongs to %v too, want HOME and READ", name, held["going_runs"])
		}
		for _, table := range records {
			if fmt.Sprint(held[table]) != fmt.Sprint(want) || (held[table] == nil) != (want == nil) {
				t.Errorf("%s: %s belongs to %v too, want %v", name, table, held[table], want)
			}
		}
	}
	require("a run that notes its sources", store(GoingRunShapeWithSources), []string{"HOME", "READ"})
	require("an Ask run of the dispatch tool, of shape goingrun.AskShape", store(GoingRunShapeWithSources+1), []string{"HOME", "READ"})
	require("an Auto-review run, of shape goingrun.AutoReviewShape", store(GoingRunShapeWithSources+2), []string{"HOME", "READ"})
	earlier := store(GoingRunShapeWithSources - 1)
	require("an earlier run", earlier, nil)
	beginFillsOf(t, database, "going_plan_rows", "going_plan_landings")
	for _, table := range goingRunRecords {
		changeRow(t, database, `update `+table+` set copied_project_keys = array[$2::text] where run_id = $1`, earlier, NobodyTarget)
	}
	require("an earlier run that is closed", earlier, []string{NobodyTarget, "HOME", "READ"})
}
