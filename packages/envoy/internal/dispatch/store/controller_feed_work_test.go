package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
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
		feeds                    map[string]int
		unpublish, wantPriority  bool
	}{
		{"published create", "ON-1", "issue.created", `[]`, map[string]int{"ON": 1}, false, false},
		{"published close", "ON-1", "issue.closed", `["status"]`, map[string]int{"ON": 1}, false, false},
		{"published child", "OFF-1", "issue.updated", `["priority","resolved_priority"]`, map[string]int{"OFF": 1, "ON": 1}, false, true},
		{"unpublished create", "OFF-1", "issue.created", `[]`, map[string]int{"OFF": 1}, false, false},
		{"unpublished close", "OFF-1", "issue.closed", `["status"]`, map[string]int{"OFF": 1}, false, false},
		{"unpublished own priority", "OFF-1", "issue.updated", `["priority"]`, map[string]int{"OFF": 1}, false, false},
		{"unpublished close of an own priority", "OFF-1", "issue.closed", `["status","priority"]`, map[string]int{"OFF": 1}, false, false},
		{"no published controllers", "OFF-1", "issue.updated", `["priority","resolved_priority"]`, map[string]int{"OFF": 1, "ON": 1}, true, true},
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
			feeds := map[string]int{}
			rows, err := tx.Query(ctx, `select project_key, count(*) from events where type = 'controller.feed' group by project_key`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var project string
				var count int
				if err := rows.Scan(&project, &count); err != nil {
					t.Fatal(err)
				}
				feeds[project] = count
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(feeds, test.feeds) {
				t.Errorf("feeds by project = %v, want %v", feeds, test.feeds)
			}
			var plannedFeeds bool
			if err := tx.QueryRow(ctx, `
				select exists (select from pg_locks where pid = pg_backend_pid() and granted
					and relation = 'public.priority_tuples'::regclass and mode = 'AccessShareLock')`).Scan(&plannedFeeds); err != nil {
				t.Fatal(err)
			}
			if plannedLocks != test.wantPriority || plannedFeeds != test.wantPriority {
				t.Errorf("controller feed priority relation locks: immediate=%t deferred=%t, want both %t", plannedLocks, plannedFeeds, test.wantPriority)
			}
		})
	}
}

func TestAControllerFeedNamesTwentyIssuesByNumberAndCountsTheRest(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	execFixture(t, ctx, database, "seed a project with a published controller", `
		insert into projects (key, name, default_assignee) values ('ON', 'Published controller', 'alice');
		insert into project_controllers (project_key, written_at, publication_revision) values ('ON', now(), 1);
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'ON-' || n, 'ON', n, 'Issue ' || n, '{"kind":"user","id":"alice"}'::jsonb, 'r' || lpad(n::text, 2, '0')
		from generate_series(1, 23) n`)
	execFixture(t, ctx, database, "let each issue serve the priority", `
		insert into priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
		                              last_seq, last_event_at, last_event_at_seq, rank, created_at)
		select 'board', key, true, false, project_key, status, closed_at, claimed_by is not null,
		       last_seq, last_event_at, last_event_at_seq, rank, created_at
		from issues`)
	execFixture(t, ctx, database, "delete the priority", `
		insert into events (seq, type, actor, payload, notify)
		values (1, 'priority.updated', '{"kind":"user","id":"alice"}', '{"id":"board","change":"deleted"}', false)`)

	var changes []map[string]string
	var text string
	if err := database.Pool.QueryRow(ctx, `
		select payload->'changes', payload->>'text' from events where type = 'controller.feed' and project_key = 'ON'`).Scan(&changes, &text); err != nil {
		t.Fatalf("read the feed: %v", err)
	}
	var keys []string
	var want []map[string]string
	for number := 1; number <= 20; number++ {
		key := fmt.Sprintf("ON-%d", number)
		keys = append(keys, key)
		want = append(want, map[string]string{"kind": "priority", "issue": key})
	}
	if !slices.EqualFunc(changes, want, maps.Equal) {
		t.Errorf("the feed holds the changes %v, want %v", changes, want)
	}
	if want := "A strategic priority of " + strings.Join(keys, ", ") + " and 3 more changed"; text != want {
		t.Errorf("the feed says %q, want %q", text, want)
	}
}
