//go:build testhooks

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
// its issue later.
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
	ask := func(issue string) string {
		t.Helper()
		var request string
		if err := database.Pool.QueryRow(t.Context(), `insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"carol"}', 'HOME', 'who holds it?', now() + interval '1 hour') returning id::text`).Scan(&request); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', $2)`, request, issue)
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
	free, held, person := ask("HOME-1"), ask("HOME-2"), ask("HOME-3")
	require("an issue that nobody holds", free, []string{"HOME"})
	require("an issue that an agent holds", held, nil)
	require("an issue that a person holds", person, []string{"HOME"})

	changeRow(t, database, `update issues set claimed_by = null, claimed_at = null where key = 'HOME-2'`)
	hold("HOME-1", agent)
	changeRow(t, database, `update going_request_sources set kind = kind`)
	changeRow(t, database, `update going_requests set project_key = project_key`)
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
	require("control: a stamp that does not ask who holds the issue", ask("HOME-1"), []string{"HOME"})
}
