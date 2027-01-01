package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheLastEventTriggersRunUnderAnEmptySearchPath holds the three trigger functions that keep
// issue_last_event to naming each table with its schema, since a trigger runs under its caller's
// search_path: with an empty one, an insert, a delete and a truncate of events each leave the table
// right. The events are a person's issue.created, which reach no other trigger with a bare name.
// The insert function also keeps enable_seqscan off, a setting that a replacement of the function
// without it drops.
func TestTheLastEventTriggersRunUnderAnEmptySearchPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('PA', 'Project A', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PA-1', 'PA', 1, 'Two events', '{"kind":"user","id":"alice"}', 'a'),
			('PA-2', 'PA', 2, 'One event', '{"kind":"user","id":"alice"}', 'b'),
			('PA-3', 'PA', 3, 'No event', '{"kind":"user","id":"alice"}', 'c');
		insert into events (id, issue_key, seq, type, actor, payload, notify)
		select e.id, e.issue_key, e.seq, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false
		from (values (101, 'PA-1', 1), (102, 'PA-2', 1), (103, 'PA-1', 2)) as e(id, issue_key, seq);
	`); err != nil {
		t.Fatalf("seed the issues and their events: %v", err)
	}
	for _, write := range []struct {
		name, statement string
		want            []string
	}{
		{"insert", `insert into public.events (id, issue_key, seq, type, actor, payload, notify)
			values (104, 'PA-2', 2, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false),
				(105, 'PA-3', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)`,
			[]string{"PA-1 PA 103", "PA-2 PA 104", "PA-3 PA 105"}},
		{"delete", `delete from public.events where id in (102, 103)`, []string{"PA-1 PA 101"}},
		{"truncate", `truncate public.events cascade`, nil},
	} {
		t.Run(write.name, func(t *testing.T) {
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `set local search_path = ''`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, write.statement); err != nil {
				t.Fatalf("%s events with an empty search_path: %v", write.name, err)
			}
			rows, err := tx.Query(ctx, `select concat_ws(' ', key, project_key, last_event_id) from public.issue_last_event order by key`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, write.want) {
				t.Errorf("after the %s, issue_last_event holds %q, want %q", write.name, got, write.want)
			}
		})
	}
	var settings []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(proconfig, '{}') from pg_proc where oid = 'public.events_issue_last_event_insert()'::regprocedure`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(settings, "enable_seqscan=off") {
		t.Errorf("the insert function runs with the settings %q, want enable_seqscan=off among them", settings)
	}
}
