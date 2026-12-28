package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAGoingRowKeepsThePlacementThatItsWriterDecided has a person who sees every project stamp each row again, after the
// missing project exists too. The control stamps the rows once more without their writer's decision.
func TestAGoingRowKeepsThePlacementThatItsWriterDecided(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('SEEN', 'Seen', 'carol', 'public'), ('HIDDEN', 'Hidden', 'dave', 'private')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('SEEN-1', 'SEEN', 1, 'Seen', 'U', '{"kind":"user","id":"carol"}'), ('HIDDEN-1', 'HIDDEN', 1, 'Hidden', 'U', '{"kind":"user","id":"dave"}')`)
	const (
		request = `insert into going_requests (id, author, project, words, ends_at)
			values ($1, '{"kind":"user","id":"carol"}', $2, 'What is next?', now() + interval '1 hour')`
		run = `insert into going_runs (id, author_login, words, context, conversation_id, level, mode, state, shape)
			values ($1, 'carol', 'What is next?', $2::jsonb, $1, 'standard', 'ask', 'queued', 1)`
	)
	rows := []struct{ name, table, insert, names, project string }{
		{"a request about a hidden project", "going_requests", request, "HIDDEN", "HIDDEN"},
		{"a request about a missing project", "going_requests", request, "LATER", "LATER"},
		{"a request about a visible project", "going_requests", request, "SEEN", "SEEN"},
		{"a run about a hidden project", "going_runs", run, `{"project":"HIDDEN"}`, "HIDDEN"},
		{"a run about a missing project", "going_runs", run, `{"project":"LATER"}`, "LATER"},
		{"a run about a visible project", "going_runs", run, `{"project":"SEEN"}`, "SEEN"},
		{"a run about a hidden issue", "going_runs", run, `{"issue":"HIDDEN-1"}`, "HIDDEN"},
		{"a run about a missing issue", "going_runs", run, `{"issue":"LATER-1"}`, "LATER"},
		{"a run about a visible issue", "going_runs", run, `{"issue":"SEEN-1"}`, "SEEN"},
	}
	id := func(index int) string { return fmt.Sprintf("96000000-0000-4000-8000-%012d", index+1) }
	as := func(viewer Viewer, work func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if err := SetViewer(t.Context(), tx, viewer); err != nil {
				return err
			}
			return work(tx)
		}); err != nil {
			t.Fatal(err)
		}
	}
	restamp := func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update going_requests set project_key = project_key; update going_runs set project_key = project_key`)
		return err
	}
	type placement struct {
		Project, Owner string
		Decided        bool
		AuthorReads    int
	}
	require := func(stage string, decided bool) {
		t.Helper()
		for index, row := range rows {
			want := placement{Project: row.project}
			if row.project == "SEEN" {
				want.AuthorReads = 1
			} else if decided {
				want = placement{Owner: "person:carol", Decided: true, AuthorReads: 1}
			}
			var got placement
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, ''), coalesce(owner, ''), writer_decides
				from `+row.table+` where id = $1`, id(index)).Scan(&got.Project, &got.Owner, &got.Decided); err != nil {
				t.Fatalf("%s, %s: %v", row.name, stage, err)
			}
			as(Viewer{Person: "carol", Sees: []string{"SEEN"}}, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local role `+RequestRole); err != nil {
					return err
				}
				return tx.QueryRow(t.Context(), `select count(*) from `+row.table+` where id = $1`, id(index)).Scan(&got.AuthorReads)
			})
			if got != want {
				t.Errorf("%s, %s: %+v, want %+v", row.name, stage, got, want)
			}
		}
		requireRowSecurityExpectedKeys(t, database, []string{"going_requests", "going_runs"})
	}

	as(Viewer{Person: "carol", Open: true, Sees: []string{"SEEN"}}, func(tx pgx.Tx) error {
		for index, row := range rows {
			if _, err := tx.Exec(t.Context(), row.insert, id(index), row.names); err != nil {
				return fmt.Errorf("%s: %w", row.name, err)
			}
		}
		return nil
	})
	require("as written", true)

	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values ('LATER', 'Later', 'dave', 'private')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('LATER-1', 'LATER', 1, 'Later', 'U', '{"kind":"user","id":"dave"}')`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, restamp); err != nil {
		t.Fatal(err)
	}
	require("stamped again by the server", true)
	everyProject := Viewer{Person: "dave", Open: true, Sees: []string{"HIDDEN", "LATER", "SEEN"}}
	as(everyProject, restamp)
	require("stamped again by a person who sees every project", true)

	for _, table := range []string{"going_requests", "going_runs"} {
		changeRow(t, database, `alter table `+table+` disable trigger zz_row_security_stamp;
			update `+table+` set writer_decides = false;
			alter table `+table+` enable trigger zz_row_security_stamp`)
	}
	as(everyProject, restamp)
	require("stamped again without the writer's decision", false)
}
