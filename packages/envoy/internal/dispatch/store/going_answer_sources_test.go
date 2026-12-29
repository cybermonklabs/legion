package store

import (
	"fmt"
	"slices"
	"testing"
)

// The answer of the command bar is made from each item that the search found, and not from the comments and messages alone.
func TestTheCommandBarsAnswerBelongsToEachOfItsSources(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"HOME", "FOUND", "HOLDER", "CLAIM", "LATER"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into agent_sessions (id, project_key) values ('holder', 'HOLDER'), ('unplaced', null)`)
	issue := func(key, project string, claimed any) {
		t.Helper()
		row := map[string]any{"key": key, "project_key": project}
		if claimed != nil {
			row["claimed_by"], row["claimed_at"] = claimed, "2001-01-01"
		}
		plant(t, database, "issues", row)
	}
	issue("FOUND-1", "FOUND", nil)
	issue("HOME-1", "HOME", map[string]any{"kind": "session", "id": "holder"})
	issue("HOME-2", "HOME", map[string]any{"kind": "session", "id": "unplaced", "project": "CLAIM"})
	issue("HOME-3", "HOME", map[string]any{"kind": "session", "id": "unplaced"})
	issue("HOME-4", "HOME", map[string]any{"kind": "user", "id": "holder", "project": "CLAIM"})
	issue("LATER-1", "LATER", nil)
	for _, asked := range []struct {
		name, source string
		want         []string
	}{
		{"an issue", "FOUND-1", []string{"FOUND", "HOME", "LATER"}},
		{"an issue that an agent of another project holds", "HOME-1", []string{"HOLDER", "HOME", "LATER"}},
		{"an issue whose claim names a project", "HOME-2", []string{"CLAIM", "HOME", "LATER"}},
		{"an issue that an agent of no project holds", "HOME-3", []string{"HOME", "LATER"}},
		{"an issue that a person holds", "HOME-4", []string{"HOME", "LATER"}},
	} {
		var request string
		if err := database.Pool.QueryRow(t.Context(), `insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"carol"}', 'HOME', 'what is late?', now() + interval '1 hour') returning id::text`).Scan(&request); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'HOME-3'), ($1, 'issue', $2) on conflict do nothing`, request, asked.source)
		changeRow(t, database, `insert into going_events (request_id, sequence, name, data) values ($1, 1, 'text', '{"text":"made from the sources"}')`, request)
		changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'LATER-1')`, request)
		for _, table := range []string{"going_requests", "going_events"} {
			key := map[string]string{"going_requests": "id", "going_events": "request_id"}[table]
			var targets []string
			if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from `+table+` where `+key+` = $1`, request).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(targets, asked.want) {
				t.Errorf("%s: %s belongs to %v too, want %v", asked.name, table, targets, asked.want)
			}
		}
	}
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
		if err := database.Pool.QueryRow(t.Context(), `insert into going_runs (id, author_login, words, context, shape, state)
			values (gen_random_uuid(), 'carol', 'what is late?', '{"project":"HOME"}', $1, 'done') returning id::text`, shape).Scan(&run); err != nil {
			t.Fatal(err)
		}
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
	earlier := store(GoingRunShapeWithSources - 1)
	require("an earlier run", earlier, nil)
	for _, table := range goingRunRecords {
		changeRow(t, database, `update `+table+` set copied_project_keys = array[$2::text] where run_id = $1`, earlier, NobodyTarget)
	}
	require("an earlier run that is closed", earlier, []string{NobodyTarget, "HOME", "READ"})
}
