package store

import (
	"context"
	"testing"
)

func TestTheAgentActivityFillRemovesRowsOrphanedBetweenTriggerMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, 20261223201202)
	exec := func(what, query string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed the project", `insert into projects (key, name, default_assignee) values ('ACTFILL', 'Activity fill', 'alice')`)
	exec("seed the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACTFILL-1', 'ACTFILL', 1, 'Activity fill', '{"kind":"user","id":"alice"}', 'U')`)
	exec("open the session's ask before its trigger exists", `insert into asks (issue_key, author, question)
		values ('ACTFILL-1', '{"kind":"session","id":"ses-interrupted-fill"}', 'Proceed?')`)
	exec("write the session's last event", `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ACTFILL-1', 1, 'comment.created', '{"kind":"session","id":"ses-interrupted-fill"}', '{}', false)`)
	exec("delete the last event while the ask remains", `delete from events where issue_key = 'ACTFILL-1'`)
	exec("delete the last ask before its trigger exists", `delete from asks where issue_key = 'ACTFILL-1'`)
	var asks int
	var noActivity bool
	if err := database.Pool.QueryRow(ctx, `select open_asks, last_activity is null from agent_activity
		where session_id = 'ses-interrupted-fill'`).Scan(&asks, &noActivity); err != nil {
		t.Fatalf("read the row left by the interrupted migration: %v", err)
	}
	if asks != 1 || !noActivity {
		t.Fatalf("interrupted migration kept (%d open asks, no activity %t), want (1, true)", asks, noActivity)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("resume the real migration runner: %v", err)
	}
	if _, err := database.FillAgentProjection(ctx); err != nil {
		t.Fatalf("run the release's projection fill: %v", err)
	}
	var kept, live int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from agent_activity where session_id = 'ses-interrupted-fill'),
		(select count(*) from (
			select actor->>'id' from events where actor->>'kind' = 'session' and actor->>'id' = 'ses-interrupted-fill'
			union
			select a.author->>'id' from asks a left join issues i on i.key = a.issue_key
			where a.author->>'kind' = 'session' and a.author->>'id' = 'ses-interrupted-fill'
			  and a.state = 'open' and (i.key is null or i.closed_at is null)
		) sources)`).Scan(&kept, &live); err != nil {
		t.Fatalf("compare the kept row with its live sources: %v", err)
	}
	if kept != live || live != 0 {
		t.Fatalf("resumed release kept %d activity rows for %d live sessions, want no orphan", kept, live)
	}
	if counted, err := database.FillAgentProjection(ctx); err != nil || counted != 0 {
		t.Fatalf("rerun the completed release fill: counted %d, error %v; want 0 and nil", counted, err)
	}
}
