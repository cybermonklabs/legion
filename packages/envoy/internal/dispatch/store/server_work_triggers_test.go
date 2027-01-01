//go:build testhooks

package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

var serverWorkTriggerOwners = []struct {
	version   int
	name      string
	functions []string
}{
	{20261229080516, "20261229080516_server_work_trigger_owners", []string{
		"record_project_made_private()",
		"projects_session_projects_swept()",
		"check_states_owe_head()",
		"check_states_owe_pull_request(text,integer)",
		"meaning_vectors_embedding_delete_stmt()",
		"check_states_owe_former_head()",
		"ci_check_map_heads_owe()",
	}},
	{20261231191501, "20261231191501_ci_mark_trigger_owners", []string{
		"check_states_owe_pull_request(text,integer)",
		"ci_check_map_heads_owe()",
	}},
}

func TestARequestsWriteKeepsTheServerWorkItsTriggersDo(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, function, projects string
		seed                     []string
		write, read              string
		before, after            string
	}{
		{
			name: "a project made private records the sessions listed on it", function: "record_project_made_private()", projects: "SEEDA",
			seed: []string{`insert into route_roster (answered, sessions, sent_at, expires_at) values (true,
				'[{"session_id":"listed","projects":["SEEDA"]},{"session_id":"elsewhere","projects":["SEEDB"]}]', now(), now() + interval '1 hour')`},
			write: `update projects set visibility = 'private' where key = 'SEEDA'`,
			read: `select (select visibility from projects where key = 'SEEDA') || ':' ||
				(select coalesce(string_agg(session_id || ' ' || project_key, ',' order by session_id, project_key), '') from session_reached_projects)`,
			before: "public:", after: "private:listed SEEDA",
		},
		{
			name: "a deleted project takes the sessions' pairs with it", function: "projects_session_projects_swept()", projects: "SWEPT",
			seed: []string{
				`insert into projects (key, name, default_assignee) values ('SWEPT', 'Swept', 'carol')`,
				`insert into session_projects (session_id, project_key) values ('wrote-there', 'SWEPT'), ('wrote-elsewhere', 'SEEDA')`,
			},
			write:  `delete from projects where key = 'SWEPT'`,
			read:   `select coalesce(string_agg(session_id, ',' order by session_id), '') from session_projects`,
			before: "wrote-elsewhere,wrote-there", after: "wrote-elsewhere",
		},
		{
			name: "a pull request's head marks its issue and an issue of a hidden project that links it", function: "check_states_owe_head()", projects: "SEEDA",
			seed: []string{
				`insert into issue_external_links (issue_key, url, kind) values ('KEYCASE-2', 'https://github.com/example/one/pull/71', 'url')`,
				`delete from check_states_owed`,
			},
			write: `insert into pull_request_heads (repo, number, head_sha, state, issue_key)
				values ('example/one', 71, repeat('a', 40), 'open', 'KEYCASE-1')`,
			read:   `select coalesce(string_agg(distinct issue_key, ',' order by issue_key), '') from check_states_owed`,
			before: "", after: "KEYCASE-1,KEYCASE-2",
		},
		{
			name: "a head that a pull request left marks its issue", function: "check_states_owe_former_head()", projects: "SEEDA",
			seed: []string{
				`insert into pull_request_heads (repo, number, head_sha, state, issue_key)
					values ('example/one', 71, repeat('b', 40), 'open', 'KEYCASE-1')`,
				`delete from check_states_owed`,
			},
			write:  `insert into pull_request_former_heads (repo, number, head_sha) values ('example/one', 71, repeat('a', 40))`,
			read:   `select coalesce(string_agg(distinct issue_key, ',' order by issue_key), '') from check_states_owed`,
			before: "", after: "KEYCASE-1",
		},
		{
			name: "an edited comment raises its list's mark at the commit", function: "comments_watermark()", projects: "SEEDA",
			seed:   []string{`insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'First words')`},
			write:  `update comments set body = 'Edited words'`,
			read:   `select (select body from comments) || ', mark ' || (select seq from comment_list_marks)`,
			before: "First words, mark 1", after: "Edited words, mark 3",
		},
		{
			name: "a deleted embedded window takes its vector copy with it", function: "meaning_vectors_embedding_delete_stmt()", projects: "SEEDA",
			seed: []string{
				`insert into comments (id, issue_key, author, body)
					values ('a6000000-0000-4000-8000-000000000001', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Windowed words')`,
				`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					values ('comment_block', 'comment/a6000000-0000-4000-8000-000000000001#b1', 'text', 'hash', 'hash',
						('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`,
			},
			write: `delete from embeddings where kind = 'comment_block' and id = 'comment/a6000000-0000-4000-8000-000000000001#b1'`,
			read: `select (select count(*) from embeddings where kind = 'comment_block') || ' windows, ' ||
				(select count(*) from meaning_vectors where kind = 'comment_block') || ' copies'`,
			before: "1 windows, 1 copies", after: "0 windows, 0 copies",
		},
	} {
		for _, owner := range []bool{true, false} {
			name := test.name
			if !owner {
				name += ", control with the caller's rights"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				facts.LoadHandWrittenRows(t, database.Pool)
				closeTheLaterTables(t, database, "check_states_owed", "meaning_vectors", "meaning_vectors_default", "session_projects", "session_reached_projects")
				seedContentProjects(t, database)
				for _, statement := range test.seed {
					contentExec(t, database, statement)
				}
				contentWant(t, database, test.read, test.before)
				if !owner {
					changeRow(t, database, `alter function public.`+test.function+` security invoker`)
				}
				err := contentIssueRequest(t.Context(), database, test.projects, func(tx pgx.Tx) error {
					tag, err := tx.Exec(t.Context(), test.write)
					if err == nil && tag.RowsAffected() != 1 {
						err = fmt.Errorf("the request changed %d rows, want one", tag.RowsAffected())
					}
					return err
				})
				if owner {
					if err != nil {
						t.Fatal(err)
					}
					contentWant(t, database, test.read, test.after)
					return
				}
				if !refusedByPolicy(err) || !strings.Contains(err.Error(), "permission denied for") {
					t.Errorf("with the caller's rights the write returned %v, want permission denied for the server's table or function", err)
				}
				contentWant(t, database, test.read, test.before)
			})
		}
	}
}

func TestServerWorkTriggerFunctionsRunAsTheirOwnerAndTheRollbackUndoesIt(t *testing.T) {
	t.Parallel()
	for _, migration := range serverWorkTriggerOwners {
		t.Run(migration.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, migrationBefore(t, migration.version))
			before := readFunctionAccess(t, database.Pool, migration.functions)

			if err := database.migrate(t.Context(), migrationsThrough(t, migration.version)); err != nil {
				t.Fatal(err)
			}
			for function, access := range readFunctionAccess(t, database.Pool, migration.functions) {
				if !access.Definer || !strings.Contains(access.Config, `"search_path=pg_catalog, public, pg_temp"`) || access.PublicExecute || access.RequestExecute {
					t.Errorf("%s after the migration = %+v, want owner rights, the fixed search_path and no caller but the owner", function, access)
				}
				if held := before[function].Config; held != "null" && !strings.Contains(access.Config, strings.Trim(held, "{}")) {
					t.Errorf("%s has the settings %s after the migration, and lost %s", function, access.Config, held)
				}
			}

			if err := runDownScript(t, database, migration.name, psqlStops); err != nil {
				t.Fatal(err)
			}
			after := readFunctionAccess(t, database.Pool, migration.functions)
			for function, want := range before {
				if got := after[function]; !got.restores(want) {
					t.Errorf("%s after the rollback = %+v, want %+v", function, got, want)
				}
			}
		})
	}
}
