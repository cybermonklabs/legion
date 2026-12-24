package asof_test

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	historyProject      = "PROJ"
	historyOtherProject = "OTHER"
	historyProjectIssue = "PROJ-1"
)

const (
	projectDefaultsRecordedFrom = `'2026-11-15T07:01:28Z'::timestamptz`
	projectDefaultRepoBegan     = `(select m.applied_at from public.schema_migrations m where m.version = 20261119000230)`
)

func init() {
	registerHistory(historyEntity{
		table: "projects",
		types: slices.Clone(contracts.DispatchEventTypes),
		owners: func(row string) string {
			return row + ".project_key is not null or (" + row + ".type = 'issue.created' and " + row + ".payload->>'project' is not null)"
		},
		ownerColumns: []string{"project_key"},
		keys:         []string{"key"},
		times: `select created_at from public.projects
			union all select ` + projectDefaultsRecordedFrom + `
			union all select ` + projectDefaultRepoBegan,
		seed: seedHistoryProjects,
		eventOf: func(eventType string) historyWrite {
			if eventType == "issue.created" {
				return historyWrite{issueOwned(historyProjectIssue), eventType, map[string]any{"project": historyProject}}
			}
			return historyWrite{projectOwned(historyProject), eventType, projectSettingsPayload(historyProject)}
		},
		commits: []historyCommitRow{
			{
				name:     "an issue's creation records the project its payload numbers it in",
				write:    historyWrite{issueOwned(historyProjectIssue), "issue.created", map[string]any{"project": historyProject}},
				recorded: true,
				columns: map[string]any{"project_key": nil, "numbered_project_key": historyProject, "assignee": nil,
					"gated_steps": nil, "default_repo": nil, "proven_sessions": nil},
			},
			{
				name:     "an access change records its event and no setting",
				write:    historyWrite{projectOwned(historyProject), "project.access_changed", model.ProjectAccessEventPayload{Project: historyProject, Change: "visibility"}},
				recorded: true,
				columns: map[string]any{"project_key": historyProject, "numbered_project_key": nil, "assignee": nil,
					"gated_steps": nil, "default_repo": nil, "proven_sessions": nil},
			},
			{
				name: "a project.updated whose proven_sessions is no boolean records none",
				write: historyWrite{projectOwned(historyProject), "project.updated",
					map[string]any{"key": historyProject, "default_repo": "acme/odd", "proven_sessions": "maybe"}},
				recorded: true,
				columns: map[string]any{"project_key": historyProject, "numbered_project_key": nil, "assignee": nil,
					"gated_steps": "[]", "default_repo": "acme/odd", "proven_sessions": nil},
				filled: true,
				read: &historyCommitRead{
					prior: historyWrite{projectOwned(historyProject), "project.updated", map[string]any{"key": historyProject, "proven_sessions": true}},
					read:  `select proven_sessions::text from projects where key = $1`, args: []any{historyProject},
					before: "true", after: "false",
				},
			},
			{
				name:  "an issue's other event records nothing",
				write: historyWrite{issueOwned(historyProjectIssue), "comment.created", map[string]any{"issue_key": historyProjectIssue}},
			},
			{
				name:  "an issue's creation whose payload names no project records nothing",
				write: historyWrite{issueOwned(historyProjectIssue), "issue.created", map[string]any{"key": historyProjectIssue}},
			},
		},
		reads: []historyReadRow{
			{"the settings of the newest project.updated at the cut", func(w world) historyRead {
				id := updateProject(w, historyProject, projectSettingsPayload(historyProject), projectsClock("10:00:00"))
				return historyRead{
					event: id, change: `update projects_history set gated_steps = '{spec}', default_repo = 'acme/history', proven_sessions = false where event_id = $1`,
					cut:  "2026-11-20T10:30:00Z",
					read: `select concat_ws('|', gated_steps::text, default_repo, proven_sessions::text) from projects where key = $1`, args: []any{historyProject},
					payload: "{criteria}|acme/payload|true", history: "{spec}|acme/history|false",
				}
			}},
			{"the default assignee of the newest change at the cut", func(w world) historyRead {
				id := changeDefaultAssignee(w, historyProject, "bob", projectsClock("10:00:00"))
				return historyRead{
					event: id, change: `update projects_history set assignee = 'dave' where event_id = $1`,
					cut: "2026-11-20T10:30:00Z", read: `select default_assignee from projects where key = $1`, args: []any{historyProject},
					payload: "bob", history: "dave",
				}
			}},
			{"the seq of the project's newest event at the cut", func(w world) historyRead {
				id := changeAccess(w, historyProject, projectsClock("10:00:00"))
				return historyRead{
					event: id, change: `update projects_history set event_seq = 99 where event_id = $1`,
					cut: "2026-11-20T10:30:00Z", read: `select last_seq::text from projects where key = $1`, args: []any{historyProject},
					payload: "2", history: "99",
				}
			}},
			{"the issues numbered in the project after the cut", func(w world) historyRead {
				id := createProjectIssue(w, historyProject, 2, projectsClock("10:00:00"))
				return historyRead{
					event: id, change: `update projects_history set numbered_project_key = 'OTHER' where event_id = $1`,
					cut: "2026-11-20T09:30:00Z", read: `select next_number::text from projects where key = $1`, args: []any{historyProject},
					payload: "2", history: "3",
				}
			}},
		},
		workload: projectsWorkload(),
		rules:    projectsRules(),
		shapes: map[string][]historyShapeColumn{
			"issue.created":   {{"numbered_project_key", []string{"project"}}},
			"project.created": {{"default_repo", []string{"default_repo"}}, {"proven_sessions", []string{"proven_sessions"}}},
			"project.updated": {{"default_repo", []string{"default_repo"}}, {"proven_sessions", []string{"proven_sessions"}}},
			"settings.project_default_assignee.updated": {{"assignee", []string{"assignee"}}},
		},
	})
}

func projectsClock(clock string) time.Time {
	at, err := time.Parse(time.RFC3339, "2026-11-20T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

var projectsMade = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func projectSettingsPayload(key string) map[string]any {
	return map[string]any{"key": key, "name": key, "gated_steps": []string{model.GatedStepCriteria},
		"default_repo": "acme/payload", "proven_sessions": true}
}

func beginDefaultRepositories(w world) {
	w.t.Helper()
	w.exec(`update schema_migrations set applied_at = '2026-11-19T00:00:00Z' where version = 20261119000230`)
}

func seedHistoryProjects(w world) {
	w.t.Helper()
	beginDefaultRepositories(w)
	w.project(historyProject, "carol", projectsMade)
	w.project(historyOtherProject, "carol", projectsMade)
	w.insertIssue(newIssue(historyProjectIssue, historyProject, 1, "Numbered", projectsMade))
	w.exec(`update projects set next_number = 2 where key = $1`, historyProject)
}

func updateProject(w world, key string, payload map[string]any, at time.Time) int64 {
	w.t.Helper()
	steps, _ := payload["gated_steps"].([]string)
	repo, _ := payload["default_repo"].(string)
	proven, _ := payload["proven_sessions"].(bool)
	w.exec(`update projects set gated_steps = $2, default_repo = nullif($3, ''), proven_sessions = $4 where key = $1`,
		key, append([]string{}, steps...), repo, proven)
	return w.event(projectOwned(key), "project.updated", alice, payload, at)
}

func changeDefaultAssignee(w world, key, assignee string, at time.Time) int64 {
	w.t.Helper()
	w.exec(`update projects set default_assignee = $2 where key = $1`, key, assignee)
	return w.event(projectOwned(key), "settings.project_default_assignee.updated", alice,
		map[string]any{"project": key, "assignee": assignee}, at)
}

func changeAccess(w world, key string, at time.Time) int64 {
	w.t.Helper()
	return w.event(projectOwned(key), "project.access_changed", alice, model.ProjectAccessEventPayload{Project: key, Change: "visibility"}, at)
}

func createProjectIssue(w world, project string, number int, at time.Time) int64 {
	w.t.Helper()
	issue := newIssue(fmt.Sprintf("%s-%d", project, number), project, number, "Numbered", at)
	w.insertIssue(issue)
	w.exec(`update projects set next_number = $2 where key = $1`, project, number+1)
	return w.issueEvent("issue.created", issue, at)
}

func projectPin(read, clock, key string, want any) historyPin {
	return historyPin{cut: clock, read: `select ` + read + ` from projects where key = $1`, args: []any{key}, want: want}
}

func projectsWorkload() []historyWorkloadRow {
	access := func(key, clock string) historyStep {
		return func(w world) { changeAccess(w, key, projectsClock(clock)) }
	}
	numbering := func(key string, number int, clock string) historyStep {
		return func(w world) { createProjectIssue(w, key, number, projectsClock(clock)) }
	}
	everyType := []historyStep{seedHistoryProjects}
	at := projectsClock("12:00:00")
	for index, eventType := range contracts.DispatchEventTypes {
		written := at.Add(time.Duration(index) * time.Second)
		everyType = append(everyType, func(w world) {
			w.event(projectOwned(historyProject), eventType, alice, projectSettingsPayload(historyProject), written)
		})
	}
	last := at.Add(time.Duration(len(contracts.DispatchEventTypes)-1) * time.Second)
	rows := []historyWorkloadRow{
		{
			name: "settings whose later write began first",
			steps: []historyStep{
				seedHistoryProjects,
				func(w world) {
					updateProject(w, historyProject, map[string]any{"key": historyProject, "gated_steps": []string{"decisions"},
						"default_repo": "acme/first", "proven_sessions": true}, projectsClock("10:30:00"))
				},
				func(w world) { changeDefaultAssignee(w, historyProject, "bob", projectsClock("10:30:00")) },
				func(w world) {
					updateProject(w, historyProject, map[string]any{"key": historyProject, "gated_steps": []string{"spec"},
						"default_repo": "acme/second", "proven_sessions": false}, projectsClock("10:10:00"))
				},
				func(w world) { changeDefaultAssignee(w, historyProject, "dave", projectsClock("10:10:00")) },
			},
			straddle: 3,
			pins: []historyPin{
				projectPin("gated_steps::text", "2026-11-20T11:00:00Z", historyProject, "{spec}"),
				projectPin("default_repo", "2026-11-20T11:00:00Z", historyProject, "acme/second"),
				projectPin("proven_sessions::text", "2026-11-20T11:00:00Z", historyProject, "false"),
				projectPin("default_assignee", "2026-11-20T11:00:00Z", historyProject, "dave"),
				projectPin("gated_steps::text", "2026-11-20T10:20:00Z", historyProject, "{spec}"),
			},
		},
		{
			name: "issue numbers whose later one began first, in two interleaved projects",
			steps: []historyStep{
				seedHistoryProjects,
				func(w world) { w.exec(`update projects set next_number = 5`) },
				numbering(historyProject, 5, "10:30:00"),
				access(historyOtherProject, "10:05:00"),
				access(historyProject, "10:05:00"),
				numbering(historyOtherProject, 5, "10:30:00"),
				numbering(historyProject, 6, "10:10:00"),
				access(historyProject, "10:10:00"),
			},
			straddle: 5,
			pins: []historyPin{
				projectPin("next_number::text", "2026-11-20T10:20:00Z", historyProject, "6"),
				projectPin("next_number::text", "2026-11-20T10:05:00Z", historyProject, "5"),
				projectPin("next_number::text", "2026-11-20T11:00:00Z", historyProject, "7"),
				projectPin("next_number::text", "2026-11-20T10:20:00Z", historyOtherProject, "5"),
				projectPin("last_seq::text", "2026-11-20T10:20:00Z", historyProject, "3"),
				projectPin("last_seq::text", "2026-11-20T10:20:00Z", historyOtherProject, "2"),
				projectPin("last_seq::text", "2026-11-20T10:07:00Z", historyProject, "2"),
			},
		},
		{
			name:  "an event of each type of the when list on the project",
			steps: everyType,
			pins: []historyPin{
				projectPin("last_seq::text", last.Format(time.RFC3339), historyProject, strconv.Itoa(len(contracts.DispatchEventTypes)+1)),
				projectPin("gated_steps::text", last.Format(time.RFC3339), historyProject, "{criteria}"),
				projectPin("default_repo", last.Format(time.RFC3339), historyProject, "acme/payload"),
				projectPin("proven_sessions::text", last.Format(time.RFC3339), historyProject, "true"),
				projectPin("last_seq::text", "2026-11-20T11:59:59Z", historyProject, "1"),
			},
		},
		{
			name: "a settings change, an access change and an issue as the release before writes them",
			steps: []historyStep{
				seedHistoryProjects,
				func(w world) {
					updateProject(w, historyProject, projectSettingsPayload(historyProject), projectsClock("10:00:00"))
				},
				func(w world) { changeDefaultAssignee(w, historyProject, "bob", projectsClock("10:30:00")) },
				access(historyProject, "11:00:00"),
				numbering(historyProject, 2, "11:30:00"),
			},
			pins: []historyPin{
				projectPin("default_repo", "2026-11-20T09:59:59Z", historyProject, nil),
				projectPin("default_repo", "2026-11-20T10:00:00Z", historyProject, "acme/payload"),
				projectPin("next_number::text", "2026-11-20T11:00:00Z", historyProject, "2"),
				projectPin("last_seq::text", "2026-11-20T11:00:00Z", historyProject, "4"),
				projectPin("default_assignee", "2026-11-20T10:29:59Z", historyProject, nil),
				projectPin("default_assignee", "2026-11-20T10:30:00Z", historyProject, "bob"),
			},
		},
		{
			name:     "two events of the project at one created_at",
			steps:    []historyStep{seedHistoryProjects, access(historyProject, "10:00:00"), access(historyProject, "10:00:00")},
			straddle: 2,
			pins: []historyPin{
				projectPin("last_seq::text", "2026-11-20T10:00:00Z", historyProject, "3"),
				projectPin("last_seq::text", "2026-11-20T09:59:59Z", historyProject, "1"),
			},
			check: func(w world) {
				requireProjectsHistoryCount(w, "the two events at 10:00", `e.project_key = '`+historyProject+`' and e.created_at = '2026-11-20T10:00:00Z'`, 2)
			},
		},
		{
			name:  "access changes, whose payload the shadow reads nothing of, move last_seq",
			steps: []historyStep{seedHistoryProjects, access(historyProject, "10:00:00"), access(historyProject, "10:30:00")},
			pins: []historyPin{
				projectPin("last_seq::text", "2026-11-20T09:30:00Z", historyProject, "1"),
				projectPin("last_seq::text", "2026-11-20T10:15:00Z", historyProject, "2"),
				projectPin("last_seq::text", "2026-11-20T10:30:00Z", historyProject, "3"),
			},
		},
		{
			name:  "access changes whose later one began first",
			steps: []historyStep{seedHistoryProjects, access(historyProject, "10:30:00"), access(historyProject, "10:10:00")},
			pins: []historyPin{
				projectPin("last_seq::text", "2026-11-20T10:05:00Z", historyProject, "1"),
				projectPin("last_seq::text", "2026-11-20T10:20:00Z", historyProject, "3"),
				projectPin("last_seq::text", "2026-11-20T11:00:00Z", historyProject, "3"),
			},
		},
		{
			name: "an issue's creation, update and comment in the project",
			steps: []historyStep{
				seedHistoryProjects,
				numbering(historyProject, 2, "10:00:00"),
				func(w world) {
					issue := newIssue("PROJ-2", historyProject, 2, "Renumbered", projectsClock("10:00:00"))
					w.issueEvent("issue.updated", issue, projectsClock("10:30:00"))
				},
				func(w world) {
					w.event(issueOwned("PROJ-2"), "comment.created", alice, map[string]any{"issue_key": "PROJ-2"}, projectsClock("11:00:00"))
				},
			},
			pins: []historyPin{
				projectPin("next_number::text", "2026-11-20T09:59:59Z", historyProject, "2"),
				projectPin("next_number::text", "2026-11-20T10:30:00Z", historyProject, "3"),
				projectPin("last_seq::text", "2026-11-20T11:00:00Z", historyProject, "1"),
			},
			check: func(w world) {
				requireProjectsHistoryCount(w, "PROJ-2's creation", `e.issue_key = 'PROJ-2' and e.type = 'issue.created'`, 1)
				requireProjectsHistoryCount(w, "PROJ-2's other events", `e.issue_key = 'PROJ-2' and e.type <> 'issue.created'`, 0)
			},
		},
	}
	return append(rows, defaultRepositoryWorkload()...)
}

func defaultRepositoryWorkload() []historyWorkloadRow {
	at := func(raw string) time.Time {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			panic(err)
		}
		return parsed
	}
	mapping := func(project, repo string, isDefault bool, raw string) historyStep {
		return func(w world) {
			w.event(projectOwned(project), "settings.repo_project.updated", alice,
				map[string]any{"mapping": map[string]any{"repo": repo, "project": project, "default": isDefault}}, at(raw))
		}
	}
	steps := []historyStep{
		func(w world) {
			beginDefaultRepositories(w)
			for _, key := range []string{"MAPPED", "CHANGED", "ROWED", "MOVED"} {
				w.project(key, "carol", projectsMade)
			}
		},
		mapping("MAPPED", "acme/first", true, "2026-11-10T00:00:00Z"),
		mapping("MAPPED", "acme/second", true, "2026-11-12T00:00:00Z"),
		mapping("MAPPED", "acme/first", false, "2026-11-12T00:00:00Z"),
		func(w world) { w.exec(`update projects set default_repo = 'acme/second' where key = 'MAPPED'`) },
		func(w world) {
			w.exec(`insert into repo_projects (repo, project, created_by, is_default, created_at) values ('acme/rowed', 'ROWED', $1, true, $2)`,
				w.encode(alice), at("2026-11-05T00:00:00Z"))
		},
		func(w world) {
			steps := []string{model.GatedStepCriteria}
			w.exec(`update projects set default_repo = 'acme/rowed', gated_steps = $1 where key = 'ROWED'`, steps)
			w.event(projectOwned("ROWED"), "project.updated", alice,
				map[string]any{"key": "ROWED", "name": "ROWED", "gated_steps": steps, "default_repo": "acme/rowed"}, at("2026-11-20T00:00:00Z"))
		},
		mapping("MOVED", "acme/old", true, "2026-11-10T00:00:00Z"),
		func(w world) {
			w.exec(`update projects set default_repo = 'acme/new' where key = 'MOVED'`)
			w.event(projectOwned("MOVED"), "project.updated", alice,
				map[string]any{"key": "MOVED", "name": "MOVED", "default_repo": "acme/new"}, at("2026-11-20T00:00:00Z"))
		},
		func(w world) {
			w.event(projectOwned("CHANGED"), "project.updated", alice,
				map[string]any{"key": "CHANGED", "name": "CHANGED", "default_repo": "acme/set"}, at("2026-11-20T00:00:00Z"))
		},
		func(w world) {
			w.event(projectOwned("CHANGED"), "project.updated", alice,
				map[string]any{"key": "CHANGED", "name": "CHANGED"}, at("2026-11-21T00:00:00Z"))
		},
	}
	var pins []historyPin
	for _, row := range []struct {
		cut, project string
		want         any
		why          string
	}{
		{"2026-11-11T00:00:00Z", "MAPPED", nil, "before the migration: unknown"},
		{"2026-11-13T00:00:00Z", "MAPPED", nil, "before the migration, after the mapping's default moved: unknown"},
		{"2026-11-18T23:59:59.999999Z", "MAPPED", nil, "one microsecond before the migration's applied_at: unknown"},
		{"2026-11-19T00:00:00Z", "MAPPED", "acme/second", "at applied_at with no event after: the present value"},
		{"2026-11-20T00:00:00Z", "MAPPED", "acme/second", "after the migration, no event since: the present value"},
		{"2026-11-10T00:00:00Z", "ROWED", nil, "a mapping row no event names, before the migration: unknown"},
		{"2026-11-19T12:00:00Z", "ROWED", nil, "after the migration, before the project's first event since: unknown"},
		{"2026-11-20T12:00:00Z", "ROWED", "acme/rowed", "after a project.updated that changed only the gated steps: that event's default_repo"},
		{"2026-11-19T12:00:00Z", "MOVED", nil, "after the migration, before the project's first change of its default since: unknown"},
		{"2026-11-20T12:00:00Z", "MOVED", "acme/new", "the first change since the migration, at the cut"},
		{"2026-11-10T00:00:00Z", "CHANGED", nil, "no mapping, before the migration: null"},
		{"2026-11-19T12:00:00Z", "CHANGED", nil, "after the migration, before the first change: null"},
		{"2026-11-20T12:00:00Z", "CHANGED", "acme/set", "the newest change at the cut"},
		{"2026-11-22T00:00:00Z", "CHANGED", nil, "a change that leaves default_repo out clears it"},
	} {
		pin := projectPin("default_repo", row.cut, row.project, row.want)
		pin.why = "the default repository of " + row.project + " at " + row.cut + ", " + row.why
		pins = append(pins, pin)
	}
	return []historyWorkloadRow{{name: "the default repository of each project at each cut", steps: steps, pins: pins}}
}

func requireProjectsHistoryCount(w world, what, where string, want int) {
	w.t.Helper()
	var count int
	if err := w.database.Pool.QueryRow(w.t.Context(),
		`select count(*) from public.projects_history h join public.events e on e.id = h.event_id where `+where).Scan(&count); err != nil {
		w.t.Fatalf("count the history rows of %s: %v", what, err)
	}
	if count != want {
		w.t.Errorf("projects: the history holds %d rows of %s, want %d", count, what, want)
	}
}

func projectsRules() []historyRuleRow {
	var nothing historyStep
	quiet := func(w world) {
		w.t.Helper()
		beginDefaultRepositories(w)
		w.exec(`insert into projects (key, name, next_number, default_assignee, default_repo, owner, visibility, slack_channels,
				slack_channels_changed_at, created_at)
			values ('PROJ', 'Project', 1, 'carol', 'acme/row', 'alice@example.com', 'public', '{C12345678}',
				'2026-11-01T01:00:00Z', '2026-11-01T00:00:00Z')`)
	}
	laterOnly := func(w world) {
		w.t.Helper()
		quiet(w)
		w.event(projectOwned(historyProject), "project.updated", alice, projectSettingsPayload(historyProject), projectsClock("12:00:00"))
	}
	row := func(name, cut, read string, variants ...historyRuleVariant) historyRuleRow {
		return historyRuleRow{name: name, seed: quiet, cut: cut, read: read + ` from projects where key = $1`, args: []any{historyProject}, variants: variants}
	}
	vary := func(name, update string, want any) historyRuleVariant {
		return historyRuleVariant{name: name, vary: func(w world) { w.exec(update) }, want: want}
	}
	return []historyRuleRow{
		row("the row gate on created_at", "2026-11-20T11:00:00Z", `select count(*)::text`,
			historyRuleVariant{name: "made before the cut", vary: nothing, want: "1"},
			vary("made after the cut", `update projects set created_at = '2026-11-21T00:00:00Z' where key = 'PROJ'`, "0")),
		{
			name: "the key, the name and the creation time are the row's", seed: quiet, cut: "2026-11-20T11:00:00Z",
			read: `select string_agg(key || '|' || name || '|' || to_char(created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS'), ',')
				from projects`,
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: "PROJ|Project|2026-11-01T00:00:00"},
				vary("changed with no event", `update projects set key = 'KEPT', name = 'Renamed', created_at = '2026-11-02T00:00:00Z'
					where key = 'PROJ'`, "KEPT|Renamed|2026-11-02T00:00:00"),
			},
		},
		row("the access columns are the row's", "2026-11-20T11:00:00Z",
			`select concat_ws('|', owner, visibility, slack_channels::text, to_char(slack_channels_changed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS'))`,
			historyRuleVariant{name: "as written", vary: nothing, want: "alice@example.com|public|{C12345678}|2026-11-01T01:00:00"},
			vary("changed with no event", `update projects set owner = 'bob@example.com', visibility = 'private',
				slack_channels = '{C23456789,G34567890}', slack_channels_changed_at = '2026-11-20T12:00:00Z' where key = 'PROJ'`,
				"bob@example.com|private|{C23456789,G34567890}|2026-11-20T12:00:00")),
		row("next_number counts back from the row's", "2026-11-20T11:00:00Z", `select next_number::text`,
			historyRuleVariant{name: "one", vary: nothing, want: "1"},
			vary("seven", `update projects set next_number = 7 where key = 'PROJ'`, "7")),
		row("the default assignee is the row's with no change after the cut", "2026-11-20T11:00:00Z", `select default_assignee`,
			historyRuleVariant{name: "carol", vary: nothing, want: "carol"},
			vary("bob", `update projects set default_assignee = 'bob' where key = 'PROJ'`, "bob")),
		row("the default assignee is unknown before Dispatch recorded it", "2026-11-15T07:01:27.999999Z", `select default_assignee`,
			historyRuleVariant{name: "carol", vary: nothing, want: nil},
			vary("bob", `update projects set default_assignee = 'bob' where key = 'PROJ'`, nil)),
		row("the default assignee is the row's from when Dispatch recorded it", "2026-11-15T07:01:28Z", `select default_assignee`,
			historyRuleVariant{name: "carol", vary: nothing, want: "carol"},
			vary("bob", `update projects set default_assignee = 'bob' where key = 'PROJ'`, "bob")),
		row("the gated steps are the row's with no project event after the cut", "2026-11-20T11:00:00Z", `select gated_steps::text`,
			historyRuleVariant{name: "none", vary: nothing, want: "{}"},
			vary("criteria", `update projects set gated_steps = '{criteria}' where key = 'PROJ'`, "{criteria}")),
		row("the default repository is the row's with no project event after the cut", "2026-11-20T11:00:00Z", `select default_repo`,
			historyRuleVariant{name: "filled", vary: nothing, want: "acme/row"},
			vary("cleared", `update projects set default_repo = null where key = 'PROJ'`, nil)),
		row("the default repository is known from its migration's applied_at", "2026-11-20T11:00:00Z", `select default_repo`,
			vary("applied before the cut", `update schema_migrations set applied_at = '2026-11-19T00:00:00Z' where version = 20261119000230`, "acme/row"),
			vary("applied after the cut", `update schema_migrations set applied_at = '2026-11-21T00:00:00Z' where version = 20261119000230`, nil)),
		row("proven_sessions is the row's with no project event after the cut", "2026-11-20T11:00:00Z", `select proven_sessions::text`,
			historyRuleVariant{name: "off", vary: nothing, want: "false"},
			vary("on", `update projects set proven_sessions = true where key = 'PROJ'`, "true")),
		{
			name: "the gated steps are none with a project event after the cut and none at or before it", seed: laterOnly,
			cut: "2026-11-20T11:00:00Z", read: `select gated_steps::text from projects where key = $1`, args: []any{historyProject},
			variants: []historyRuleVariant{
				{name: "none", vary: nothing, want: "{}"},
				vary("criteria", `update projects set gated_steps = '{criteria}' where key = 'PROJ'`, "{}"),
			},
		},
		{
			name: "proven_sessions is false with a project event after the cut and none at or before it", seed: laterOnly,
			cut: "2026-11-20T11:00:00Z", read: `select proven_sessions::text from projects where key = $1`, args: []any{historyProject},
			variants: []historyRuleVariant{
				{name: "off", vary: nothing, want: "false"},
				vary("on", `update projects set proven_sessions = true where key = 'PROJ'`, "false"),
			},
		},
		{
			name: "proven_sessions is false where the newest project event at the cut carries none, whatever the row holds",
			seed: func(w world) {
				quiet(w)
				w.event(projectOwned(historyProject), "project.updated", alice, map[string]any{"key": historyProject, "name": "Project"},
					projectsClock("10:00:00"))
			},
			cut: "2026-11-20T11:00:00Z", read: `select proven_sessions::text from projects where key = $1`, args: []any{historyProject},
			variants: []historyRuleVariant{
				{name: "off", vary: nothing, want: "false"},
				vary("on", `update projects set proven_sessions = true where key = 'PROJ'`, "false"),
			},
		},
		{
			name: "an event's default repository counts from its migration's applied_at",
			seed: func(w world) {
				quiet(w)
				w.event(projectOwned(historyProject), "project.updated", alice,
					map[string]any{"key": historyProject, "name": "Project", "default_repo": "acme/payload"}, time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC))
			},
			cut: "2026-11-20T11:00:00Z", read: `select default_repo from projects where key = $1`, args: []any{historyProject},
			variants: []historyRuleVariant{
				vary("applied before the event", `update schema_migrations set applied_at = '2026-11-16T00:00:00Z' where version = 20261119000230`, "acme/payload"),
				vary("applied after the event", `update schema_migrations set applied_at = '2026-11-19T00:00:00Z' where version = 20261119000230`, "acme/row"),
			},
		},
	}
}
