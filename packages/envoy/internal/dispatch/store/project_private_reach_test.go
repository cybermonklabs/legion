package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAProjectMadePrivateRecordsSessionsListedBeforeItsCommit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, owner) values ('LATE', 'Late roster', 'owner', 'owner');
		insert into route_roster (id, answered, sessions, sent_at, expires_at)
		values (true, true, '[{"session_id":"late-roster"}]', now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions, expires_at = excluded.expires_at;
	`); err != nil {
		t.Fatal(err)
	}
	change, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer change.Rollback(ctx)
	if _, err := change.Exec(ctx, `update projects set visibility = 'private' where key = 'LATE'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update route_roster set sessions = '[{"session_id":"late-roster","projects":["LATE"]}]' where id = true`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_reached_projects where session_id = 'late-roster'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 0 {
		t.Fatalf("uncommitted privacy change recorded %d reached projects, want none", before)
	}
	if err := change.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(ctx, `select project_key from session_reached_projects where session_id = 'late-roster' order by project_key`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"LATE"}) {
		t.Fatalf("privacy commit recorded reached projects %q, want [LATE] from the listener's committed late answer", got)
	}
}
