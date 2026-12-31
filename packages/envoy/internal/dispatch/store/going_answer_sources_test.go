package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestTheCommandBarsAnswerBelongsToEachOfItsSources: the answer is made from each item that the search found, and from the
// agent that held an issue when the search read it. The answer waits, or is closed, while that agent has no project.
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
		{"an issue that the agent still holds", []source{{"session", "holder"}, {"issue", "HOME-2"}}, "", []string{"HOLDER", "HOME", "LATER"}},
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
		}
		for _, table := range []string{"going_requests", "going_events"} {
			if targets := targetsOf(table); !slices.Equal(targets, asked.want) {
				t.Errorf("%s: %s belongs to %v too, want %v", asked.name, table, targets, asked.want)
			}
		}
	}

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

// TestAnAnswerAboutAHeldIssueWaitsWithoutItsAgent: a server that stores no source for the agent that holds an issue leaves
// the answer unfinished, also once the agent has let the issue go. An answer that is finished stays so when an agent takes
// its issue later. An answer is finished too where the server says that it read the holder and named none.
func TestAnAnswerAboutAHeldIssueWaitsWithoutItsAgent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const agent = `{"kind":"session","id":"holder"}`
	plant(t, database, "projects", map[string]any{"key": "HOME"})
	for number := 1; number <= 3; number++ {
		plant(t, database, "issues", map[string]any{"key": fmt.Sprintf("HOME-%d", number), "project_key": "HOME", "number": number})
	}
	hold := func(issue, actor string) {
		t.Helper()
		changeRow(t, database, `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, issue, actor)
	}
	hold("HOME-2", agent)
	hold("HOME-3", `{"kind":"user","id":"holder"}`)
	beginFillsOf(t, database, "going_requests", "going_request_sources", "going_events")
	ask := func(issue string, unnamed *bool) string {
		t.Helper()
		var request string
		if err := database.Pool.QueryRow(t.Context(), `insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"carol"}', 'HOME', 'who holds it?', now() + interval '1 hour') returning id::text`).Scan(&request); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id, holder_unnamed) values ($1, 'issue', $2, $3)`, request, issue, unnamed)
		changeRow(t, database, `insert into going_events (request_id, sequence, name, data) values ($1, 1, 'text', '{"text":"the holder"}')`, request)
		return request
	}
	require := func(name, request string, want []string) {
		t.Helper()
		for table, key := range map[string]string{"going_requests": "id", "going_events": "request_id"} {
			var targets []string
			if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from `+table+` where `+key+` = $1`, request).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(targets, want) || (targets == nil) != (want == nil) {
				t.Errorf("%s: %s belongs to %v too, want %v", name, table, targets, want)
			}
		}
	}
	yes, no := true, false
	free, held, person := ask("HOME-1", nil), ask("HOME-2", nil), ask("HOME-3", nil)
	unnamed, denied := ask("HOME-2", &yes), ask("HOME-2", &no)
	require("an issue that nobody holds", free, []string{"HOME"})
	require("an issue that an agent holds", held, nil)
	require("an issue that a person holds", person, []string{"HOME"})
	require("an issue whose holder the server read and did not name", unnamed, []string{"HOME"})
	require("an issue that an agent holds, without the mark", denied, nil)

	changeRow(t, database, `update issues set claimed_by = null, claimed_at = null where key = 'HOME-2'`)
	hold("HOME-1", agent)
	changeRow(t, database, `update going_request_sources set kind = kind`)
	changeRow(t, database, `update going_requests set project_key = project_key`)
	require("an issue that the unnamed agent let go after the answer", unnamed, []string{"HOME"})
	require("an issue that an agent took after the answer", free, []string{"HOME"})
	require("an issue that the agent let go after the answer", held, nil)

	stamp, err := RowSecurityClasses.stampSQL("going_request_sources")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stamp, unnamedHolderStep) {
		t.Fatal("the stamp of going_request_sources does not ask who holds the issue")
	}
	changeRow(t, database, strings.ReplaceAll(stamp, unnamedHolderStep, ""))
	require("control: a stamp that does not ask who holds the issue", ask("HOME-1", nil), []string{"HOME"})
	if !strings.Contains(stamp, holderNotUnnamed) {
		t.Fatal("the stamp of going_request_sources does not ask whether the server named the holder")
	}
	changeRow(t, database, strings.ReplaceAll(stamp, holderNotUnnamed, ""))
	require("control: a stamp that does not know the mark", ask("HOME-1", &yes), nil)
}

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
