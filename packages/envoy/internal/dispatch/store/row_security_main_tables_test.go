package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

var listedOutsider = Viewer{Person: "eve", Sees: []string{"PUB"}, Open: true}

func openListedIssues(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee, visibility, owner) values
			('PUB', 'Visible', 'alice', 'public', 'alice'), ('PRIV', 'Hidden', 'alice', 'private', 'alice');
		insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
			('PRIV-1', 'PRIV', 1, 'Hidden parent', null, '{"kind":"user","id":"alice"}', '1'),
			('PRIV-2', 'PRIV', 2, 'Hidden issue', null, '{"kind":"user","id":"alice"}', '2'),
			('PUB-1', 'PUB', 1, 'Visible child', 'PRIV-1', '{"kind":"user","id":"alice"}', '3'),
			('PUB-2', 'PUB', 2, 'Visible issue', null, '{"kind":"user","id":"alice"}', '4');
		insert into events (issue_key, seq, type, actor, payload, notify) values
			('PRIV-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false),
			('PUB-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false);
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id) values
			('PRIV-1', '00000000-0000-4000-8000-000000000921', 1, 'a', 'step', 1, 1, 'hidden-worker', '00000000-0000-4000-8000-000000000923'),
			('PUB-1', '00000000-0000-4000-8000-000000000922', 1, 'a', 'step', 1, 1, 'visible-worker', '00000000-0000-4000-8000-000000000924');
		insert into workflow_run_launch_seals (issue_key, run_id, launch) values
			('PRIV-1', '00000000-0000-4000-8000-000000000921', 2), ('PUB-1', '00000000-0000-4000-8000-000000000922', 2);
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks) values
			('PRIV-1', '00000000-0000-4000-8000-000000000921', 1, 'Hidden words', 'passed', '', '{}'),
			('PUB-1', '00000000-0000-4000-8000-000000000922', 1, 'Visible words', 'passed', '', '{}');
		insert into search_builtin_ranking default values`)
	return database
}

// TestTheCopiesOfAnIssueTakeItsProject has a writer name another project than the issue's, in each way that the server writes
// the two tables.
func TestTheCopiesOfAnIssueTakeItsProject(t *testing.T) {
	t.Parallel()
	database := openListedIssues(t)
	for table, columns := range map[string][2]string{
		"issue_folds":      {"key_folded, title_folded", "'priv-1', 'hidden parent'"},
		"issue_last_event": {"last_event_id", "1"},
	} {
		t.Run(table, func(t *testing.T) {
			insert := "insert into " + table + " (key, project_key, " + columns[0] + ") values ('PRIV-1', 'PUB', " + columns[1] + ")"
			writes := []struct{ name, statement string }{
				{"an insert that updates the stored row", insert + " on conflict (key) do update set project_key = excluded.project_key"},
				{"an update", "update " + table + " set project_key = 'PUB' where key = 'PRIV-1'"},
				{"an insert", "with gone as (delete from " + table + " where key = 'PRIV-1') select 1; " + insert},
			}
			stored := func() (project string) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), "select project_key from "+table+" where key = 'PRIV-1'").Scan(&project); err != nil {
					t.Fatal(err)
				}
				return project
			}
			for _, write := range writes {
				changeRow(t, database, write.statement)
				if project := stored(); project != "PRIV" {
					t.Errorf("%s that names project PUB stores issue PRIV-1 under %s, so its readers see the hidden issue", write.name, project)
				}
			}
			changeRow(t, database, "drop trigger zz_row_security_stamp on "+table)
			changeRow(t, database, writes[1].statement)
			if project := stored(); project != "PUB" {
				t.Errorf("without its stamp the row is under %s, want PUB, or the writes above prove nothing", project)
			}
		})
	}
}

func TestARequestReadsNoRowOfAHiddenIssueInTheListAndRunTables(t *testing.T) {
	t.Parallel()
	database := openListedIssues(t)
	ctx := t.Context()
	request, err := OpenRequestPoolForTest(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	outsider := WithViewer(ctx, listedOutsider)
	member := WithViewer(ctx, Viewer{Person: "alice", Sees: []string{"PRIV", "PUB"}, Open: true})
	for _, table := range []struct {
		name, key string
		all       []string
	}{
		{"issue_folds", "key", []string{"PRIV-1", "PRIV-2", "PUB-1", "PUB-2"}},
		{"issue_last_event", "key", []string{"PRIV-1", "PUB-1"}},
		{"issues_never_appended", "key", []string{"PRIV-1", "PRIV-2", "PUB-1", "PUB-2"}},
		{"workflow_run_launches", "issue_key", []string{"PRIV-1", "PUB-1"}},
		{"workflow_run_launch_seals", "issue_key", []string{"PRIV-1", "PUB-1"}},
		{"workflow_run_reports", "issue_key", []string{"PRIV-1", "PUB-1"}},
	} {
		t.Run(table.name, func(t *testing.T) {
			keys := `select coalesce(array_agg(` + table.key + ` order by ` + table.key + `), '{}') from public.` + table.name
			visible := slices.DeleteFunc(slices.Clone(table.all), func(key string) bool { return strings.HasPrefix(key, "PRIV-") })
			requireProjectionKeys(t, ctx, database.Pool, keys, table.all)
			requireProjectionKeys(t, member, request, keys, table.all)
			requireProjectionKeys(t, outsider, request, keys, visible)
		})
	}
	t.Run("search_builtin_ranking", func(t *testing.T) {
		const count = `select count(*) from public.search_builtin_ranking`
		var stored int
		if err := database.Pool.QueryRow(ctx, count).Scan(&stored); err != nil || stored != 1 {
			t.Fatalf("the owner reads %d rows (%v), want the 1 stored", stored, err)
		}
		for _, statement := range []string{count, `insert into public.search_builtin_ranking default values`} {
			if _, err := request.Exec(member, statement); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("a request's %q answers %v, want SQLSTATE 42501", statement, err)
			}
		}
	})
}

// The project of a child's event is the child's. So this event is hidden on a visible issue, and a writer who sees a
// child may append one to a parent that is hidden from them.
const hiddenChildEvent = `insert into events (id, issue_key, seq, type, actor, payload, notify) values
	(900, 'PUB-1', 2, 'child.status', '{"kind":"user","id":"alice"}', '{"child_key":"PRIV-2","from":"todo","to":"done"}', false)`

func TestAnIssuesLastEventCountsTheEventsThatItsWriterMayNotRead(t *testing.T) {
	t.Parallel()
	database := openListedIssues(t)
	ctx := t.Context()
	for _, test := range []struct {
		name, function, issue string
		seed                  []string
		write                 string
	}{
		{
			name: "a visible child's event on its hidden parent", function: "events_issue_last_event_insert", issue: "PRIV-1",
			write: `insert into events (issue_key, seq, type, actor, payload, notify) values
				('PRIV-1', 2, 'child.status', '{"kind":"user","id":"eve"}', '{"child_key":"PUB-1","from":"todo","to":"done"}', false)`,
		},
		{
			name: "an older event of an issue that has no row", function: "events_issue_last_event_insert", issue: "PUB-1",
			seed: []string{hiddenChildEvent, `delete from issue_last_event where key = 'PUB-1'`},
			write: `insert into events (id, issue_key, seq, type, actor, payload, notify) values
				(800, 'PUB-1', 3, 'issue.updated', '{"kind":"user","id":"eve"}', '{}', false)`,
		},
		{
			name: "the delete of a newer event", function: "events_issue_last_event_delete", issue: "PUB-1",
			seed: []string{hiddenChildEvent, `insert into events (id, issue_key, seq, type, actor, payload, notify) values
				(901, 'PUB-1', 3, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`},
			write: `delete from events where id = 901`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			after := func(t *testing.T, before ...string) (stored, newest int64) {
				t.Helper()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				for _, statement := range slices.Concat(before, test.seed) {
					graphRelationshipExec(t, tx, statement)
				}
				if err := SetViewer(ctx, tx, listedOutsider); err != nil {
					t.Fatal(err)
				}
				graphRelationshipExec(t, tx, `set local role `+RequestRole)
				if tag, err := tx.Exec(ctx, test.write); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("the outsider's write changed %d events (%v), want 1", tag.RowsAffected(), err)
				}
				graphRelationshipExec(t, tx, `reset role`)
				if err := tx.QueryRow(ctx, `select coalesce((select last_event_id from issue_last_event where key = $1), 0),
					(select max(id) from events where issue_key = $1)`, test.issue).Scan(&stored, &newest); err != nil {
					t.Fatal(err)
				}
				return stored, newest
			}
			if stored, newest := after(t); stored != newest {
				t.Errorf("%s stores the last event %d, want its newest %d", test.issue, stored, newest)
			}
			if stored, newest := after(t, `alter function public.`+test.function+`() security invoker`); stored == newest {
				t.Errorf("control: with %s as the writer %s still stores its newest event %d", test.function, test.issue, newest)
			}
		})
	}
}

func TestTheIssueListMaintenanceKeepsItsOtherSettings(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	maintenance := []string{
		"events_issue_last_event_delete", "events_issue_last_event_insert", "events_issue_last_event_truncate",
		"issue_folds_truncate", "issue_folds_write", "issues_never_appended_truncate", "issues_never_appended_write",
	}
	down, err := migrationFiles.ReadFile("migrations/20261227153001_issue_list_maintenance.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	type function struct {
		Name          string
		Owner, Public bool
		Settings      []string
	}
	read := func(q Queryer) []function {
		t.Helper()
		rows, err := q.Query(t.Context(), `select p.proname::text, p.prosecdef, has_function_privilege('public'::name, p.oid, 'EXECUTE'),
			coalesce((select array_agg(setting order by setting) from unnest(p.proconfig) setting), '{}')
			from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = any($1) order by 1`, maintenance)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[function])
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	require := func(state string, held []function, owner bool, shared ...string) {
		t.Helper()
		if len(held) != len(maintenance) {
			t.Fatalf("%s: the catalog holds %d of the %d functions", state, len(held), len(maintenance))
		}
		for _, function := range held {
			want := slices.Clone(shared)
			if function.Name == "events_issue_last_event_insert" {
				want = slices.Insert(want, 0, "enable_seqscan=off")
			}
			if function.Owner != owner || function.Public == owner || !slices.Equal(function.Settings, want) {
				t.Errorf("%s: %+v, want it to run as the owner %t, open to every role %t, with the settings %q", state, function, owner, !owner, want)
			}
		}
	}
	require("migrated", read(database.Pool), true, "search_path=pg_catalog, public, pg_temp")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	graphRelationshipExec(t, tx, string(down))
	require("rolled back", read(tx), false)
}

func TestARefusedRunIsReadWhereEachProjectThatItNamesIs(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('HID', 'Shorter', 'carol'), ('HIDES', 'Longer', 'carol')`)
	// These are the words that the releases before the policy stored.
	named := func(repository, projects string) string {
		return repository + `, the repository GitHub names run 7001 by, is the default repository of the projects ` + projects + `: a run's results are recorded for the one project whose default repository the run's repository is, so Dispatch records them for none of these until one of them defaults to another repository`
	}
	for _, run := range []struct{ name, project, reason string }{
		{"names the hidden project", "VISA", named("acme/default", "HIDE, VISA")},
		{"of the hidden project", "HIDE", named("acme/default", "HIDE, VISA")},
		{"names keys around the hidden one", "VISA", named("acme/default", "HID, HIDES, VISA")},
		{"of a repository with the hidden key", "VISA", named("HIDE/default", "HID, VISA")},
		{"quotes the sentence", "VISA", `the report of job "unit", spec-report-unit-1, holds a run of the test "acme/default, the repository GitHub names run 1 by, is the default repository of the projects HIDE, VISA: one" of "pkg"`},
		{"names its own project", "VISA", "acme/default, the repository GitHub names run 7001 by, is not the default repository of project VISA"},
		{"was recorded", "VISA", ""},
	} {
		changeRow(t, database, `
			insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, reason_code, reason, results)
			select 'acme/default', count(*) + 1, 1, $1, $2, 'push', repeat('1', 40),
				case when $3 = '' then 'recorded' else 'refused' end, case when $3 <> '' then 'REPOSITORY_NOT_THE_PROJECTS' end, nullif($3, ''), 0
			from spec_check_run_reads`, run.project, run.name, run.reason)
	}
	const runs = `select workflow_path from spec_check_run_reads order by run_id`
	every := []string{"names the hidden project", "of the hidden project", "names keys around the hidden one",
		"of a repository with the hidden key", "quotes the sentence", "names its own project", "was recorded"}
	outside := repositoryReader{"an open viewer of every project but HIDE", "HID,HIDES,VISA", true}

	requireRepositoryRows(t, database, outside, "as stored", "", runs, every[2:]...)
	requireRepositoryRows(t, database, limitedOutsider, "as stored", "", runs, every[4:]...)
	requireRepositoryRows(t, database, limitedMember, "as stored", "", runs)
	requireRepositoryRows(t, database, repositoryReader{"an open viewer of every project", "HID,HIDE,HIDES,VISA", true}, "as stored", "", runs, every...)
	requireRepositoryRows(t, database, outside, "while no project is private", `update projects set visibility = 'public'`, runs, every...)

	former, err := RowSecurityPredicate(repositoryEventRegistry, "spec_check_run_reads", "", requestRowViewer)
	if err != nil {
		t.Fatal(err)
	}
	requireRepositoryRows(t, database, outside, "by the row's own project alone",
		"alter policy "+RowSecurityPolicyName+" on public.spec_check_run_reads using ("+former+")", runs,
		slices.Concat(every[:1], every[2:])...)
}
