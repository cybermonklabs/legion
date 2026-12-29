package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestTheCommandBarsAnswerBelongsToEachOfItsSources: the answer is made from each item that the search found, and from the
// agent that held an issue when the search read it. The answer waits, or is closed, while that agent has no project. The claim that
// the issue holds now says nothing.
func TestTheCommandBarsAnswerBelongsToEachOfItsSources(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"AGENT", "CLAIM", "FOUND", "HOLDER", "HOME", "LATER"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into agent_sessions (id, project_key) values ('holder', 'HOLDER'), ('unplaced', null), ('claiming', null)`)
	for key, claimed := range map[string]any{"FOUND-1": nil, "HOME-1": nil, "HOME-2": map[string]any{"kind": "session", "id": "holder"}, "LATER-1": nil} {
		project, number, _ := strings.Cut(key, "-")
		row := map[string]any{"key": key, "project_key": project, "number": number}
		if claimed != nil {
			row["claimed_by"], row["claimed_at"] = claimed, "2001-01-01"
		}
		plant(t, database, "issues", row)
	}
	beginFillsOf(t, database, "going_requests", "going_request_sources", "going_events")
	type source struct{ kind, id string }
	var request string
	for _, asked := range []struct {
		name    string
		sources []source
		agent   string
		want    []string
	}{
		{"an issue", []source{{"issue", "FOUND-1"}}, "", []string{"FOUND", "LATER"}},
		{"an issue that an agent of another project held", []source{{"issue", "HOME-1"}, {"session", "holder"}}, "", []string{"HOLDER", "HOME", "LATER"}},
		{"an issue that an agent took after the search read it", []source{{"issue", "HOME-2"}}, "", []string{"HOME", "LATER"}},
		{"an issue that an agent without a project held", []source{{"issue", "HOME-1"}, {"session", "unplaced"}}, "unplaced", []string{"AGENT", "HOME", "LATER"}},
		{"an issue that an agent held whom nobody stored", []source{{"issue", "HOME-1"}, {"session", "unknown"}}, "unknown", []string{"AGENT", "HOME", "LATER"}},
		{"an issue whose claim named a project", []source{{"issue", "HOME-1"}, {"session", "claiming"}, {"project", "CLAIM"}}, "claiming", []string{"AGENT", "CLAIM", "HOME", "LATER"}},
	} {
		if err := database.Pool.QueryRow(t.Context(), `insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"carol"}', 'HOME', 'what is late?', now() + interval '1 hour') returning id::text`).Scan(&request); err != nil {
			t.Fatal(err)
		}
		for _, one := range asked.sources {
			changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`, request, one.kind, one.id)
		}
		changeRow(t, database, `insert into going_events (request_id, sequence, name, data) values ($1, 1, 'text', '{"text":"made from the sources"}')`, request)
		changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'LATER-1')`, request)
		targetsOf := func(table string) []string {
			t.Helper()
			key := map[string]string{"going_requests": "id", "going_events": "request_id"}[table]
			var targets []string
			if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from `+table+` where `+key+` = $1`, request).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			return targets
		}
		if asked.agent != "" {
			for _, table := range []string{"going_requests", "going_events"} {
				if targets := targetsOf(table); targets != nil && !slices.Contains(targets, NobodyTarget) {
					t.Errorf("%s: %s belongs to %v too while the agent has no project, want it waiting or closed", asked.name, table, targets)
				}
			}
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'AGENT', true)
				on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker`, asked.agent)
			changeRow(t, database, `update going_request_sources set kind = kind where request_id = $1`, request)
		}
		for _, table := range []string{"going_requests", "going_events"} {
			if targets := targetsOf(table); !slices.Equal(targets, asked.want) {
				t.Errorf("%s: %s belongs to %v too, want %v", asked.name, table, targets, asked.want)
			}
		}
	}

	// The control takes an agent without a project for one that adds nothing.
	stamp, err := RowSecurityClasses.stampSQL("going_request_sources")
	if err != nil {
		t.Fatal(err)
	}
	const placed = "p.project_key is not null"
	if !strings.Contains(stamp, placed) {
		t.Fatal("the stamp of going_request_sources does not ask whether the agent has a project")
	}
	changeRow(t, database, strings.ReplaceAll(stamp, placed, "true"))
	var targets []string
	if err := database.Pool.QueryRow(t.Context(), `insert into going_requests (author, project, words, ends_at)
		values ('{"kind":"user","id":"carol"}', 'HOME', 'what is late?', now() + interval '1 hour') returning id::text`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into agent_sessions (id) values ('control')`)
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'HOME-1'), ($1, 'session', 'control')`, request)
	if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from going_requests where id = $1`, request).Scan(&targets); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(targets, []string{"HOME"}) {
		t.Errorf("control: an answer whose agent has no project belongs to %v too, want it finished with HOME alone", targets)
	}
}

// beginFillsOf marks the fills of tables as begun: until then no row passes on the projects that it learns first.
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
	beginFillsOf(t, database, "going_plan_rows", "going_plan_landings")
	for _, table := range goingRunRecords {
		changeRow(t, database, `update `+table+` set copied_project_keys = array[$2::text] where run_id = $1`, earlier, NobodyTarget)
	}
	require("an earlier run that is closed", earlier, []string{NobodyTarget, "HOME", "READ"})
}
