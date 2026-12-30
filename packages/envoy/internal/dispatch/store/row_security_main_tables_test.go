package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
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
