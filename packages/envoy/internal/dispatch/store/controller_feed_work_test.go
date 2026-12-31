package store

import (
	"context"
	"testing"
)

func TestControllerFeedTriggersOnlyReadPriorityRelationsForFanout(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	execFixture(t, ctx, database, "seed projects with and without a published controller", `
		insert into projects (key, name, default_assignee) values
			('OFF', 'No published controller', 'alice'), ('ON', 'Published controller', 'alice');
		insert into project_controllers (project_key, written_at, publication_revision) values
			('OFF', now(), null), ('ON', now(), 1);
		insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
			('OFF-1', 'OFF', 1, 'Source', null, '{"kind":"user","id":"alice"}', 'a'),
			('ON-1', 'ON', 1, 'Own project', null, '{"kind":"user","id":"alice"}', 'b'),
			('ON-2', 'ON', 2, 'Cross-project child', 'OFF-1', '{"kind":"user","id":"alice"}', 'c');`)

	for _, test := range []struct {
		name, key, kind, changed string
		feeds                    int
		unpublish, wantPriority  bool
	}{
		{"published create", "ON-1", "issue.created", `[]`, 1, false, false},
		{"published close", "ON-1", "issue.closed", `["status"]`, 1, false, false},
		{"published child", "OFF-1", "issue.updated", `["priority","resolved_priority"]`, 1, false, true},
		{"unpublished create", "OFF-1", "issue.created", `[]`, 0, false, false},
		{"unpublished close", "OFF-1", "issue.closed", `["status"]`, 0, false, false},
		{"unpublished own priority", "OFF-1", "issue.updated", `["priority"]`, 0, false, false},
		{"no published controllers", "OFF-1", "issue.updated", `["priority","resolved_priority"]`, 0, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if test.unpublish {
				if _, err := tx.Exec(ctx, `update project_controllers set publication_revision = null where project_key = 'ON'`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify)
				select key, 1, $2::text, created_by,
					jsonb_build_object('project', project_key, 'title', title, 'changed', $3::jsonb,
						'priority', 2, 'resolved_priority', 2), false
				from issues where key = $1`, test.key, test.kind, test.changed); err != nil {
				t.Fatal(err)
			}
			var plannedLocks bool
			if err := tx.QueryRow(ctx, `
				select exists (select from pg_locks where pid = pg_backend_pid() and granted
					and relation = 'public.priority_members'::regclass and mode = 'AccessShareLock')`).Scan(&plannedLocks); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `set constraints events_controller_feed immediate`); err != nil {
				t.Fatal(err)
			}
			var feeds int
			if err := tx.QueryRow(ctx, `select count(*) from events where type = 'controller.feed' and project_key = 'ON'`).Scan(&feeds); err != nil {
				t.Fatal(err)
			}
			if feeds != test.feeds {
				t.Errorf("published controller got %d feeds, want %d", feeds, test.feeds)
			}
			var plannedFeeds bool
			if err := tx.QueryRow(ctx, `
				select exists (select from pg_locks where pid = pg_backend_pid() and granted
					and relation = 'public.priority_nodes'::regclass and mode = 'AccessShareLock')`).Scan(&plannedFeeds); err != nil {
				t.Fatal(err)
			}
			if plannedLocks != test.wantPriority || plannedFeeds != test.wantPriority {
				t.Errorf("controller feed priority relation locks: immediate=%t deferred=%t, want both %t", plannedLocks, plannedFeeds, test.wantPriority)
			}
		})
	}
}
