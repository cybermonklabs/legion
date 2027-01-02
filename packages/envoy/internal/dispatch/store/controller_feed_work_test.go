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
		want = append(want, map[string]string{"kind": "priority", "issue": key, "field": "deleted"})
	}
	if !slices.EqualFunc(changes, want, maps.Equal) {
		t.Errorf("the feed holds the changes %v, want %v", changes, want)
	}
	if want := "A strategic priority that " + strings.Join(keys, ", ") + " and 3 more serve was deleted"; text != want {
		t.Errorf("the feed says %q, want %q", text, want)
	}
}

// TestAControllerFeedSaysWhatChangedWhereTheDataTellsIt: a move from a parent that serves a deleted
// priority to one that serves a live priority says only that the issue now serves another strategic
// priority. A move out from under a parent that serves a deleted priority alone, and a move out from
// under a parent that no event names, say only that the strategic priorities of the issue changed,
// as the feed said before, and hold the issue alone.
func TestAControllerFeedSaysWhatChangedWhereTheDataTellsIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	execFixture(t, ctx, database, "seed a project with a published controller, two serving parents and three children", `
		insert into projects (key, name, default_assignee) values ('ON', 'Published controller', 'alice');
		insert into project_controllers (project_key, written_at, publication_revision) values ('ON', now(), 1);
		insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
			('ON-1', 'ON', 1, 'Serves a live priority', null, '{"kind":"user","id":"alice"}', 'a'),
			('ON-2', 'ON', 2, 'Serves a deleted priority', null, '{"kind":"user","id":"alice"}', 'b'),
			('ON-3', 'ON', 3, 'Moves under the live one', 'ON-2', '{"kind":"user","id":"alice"}', 'c'),
			('ON-4', 'ON', 4, 'Leaves the deleted one', 'ON-2', '{"kind":"user","id":"alice"}', 'd'),
			('ON-5', 'ON', 5, 'Leaves a parent that no event names', 'ON-1', '{"kind":"user","id":"alice"}', 'e');
		insert into events (issue_key, seq, type, actor, payload, notify) values
			('ON-3', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"project":"ON","title":"Moves under the live one","parent":"ON-2"}', false),
			('ON-4', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"project":"ON","title":"Leaves the deleted one","parent":"ON-2"}', false),
			('ON-5', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"project":"ON","title":"Leaves a parent that no event names"}', false);
		insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
			('priority', 'live-goal', 'priority', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0),
			('priority', 'gone-goal', 'priority', 'project', 'gone', now(), '{"kind":"user","id":"alice"}', 0);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('issue', 'ON-1', 'advances', 'priority', 'live-goal', now(), '{"kind":"user","id":"alice"}', 0, true),
			('issue', 'ON-2', 'advances', 'priority', 'gone-goal', now(), '{"kind":"user","id":"alice"}', 0, true)`)

	for _, step := range []struct {
		what, issue, parent, text string
		changes                   []map[string]string
	}{
		{"a move from a parent that serves a deleted priority to one that serves a live one", "ON-3", "'ON-1'",
			"ON-3 now serves another strategic priority", []map[string]string{{"kind": "membership", "issue": "ON-3", "after": "serves"}}},
		{"a move out from under a parent that serves a deleted priority alone", "ON-4", "null",
			"The strategic priorities of ON-4 changed", []map[string]string{{"kind": "membership", "issue": "ON-4"}}},
		{"a move out from under a parent that no event names", "ON-5", "null",
			"The strategic priorities of ON-5 changed", []map[string]string{{"kind": "membership", "issue": "ON-5"}}},
	} {
		execFixture(t, ctx, database, step.what, `
			update issues set parent_key = `+step.parent+` where key = '`+step.issue+`';
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, 2, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('project', project_key, 'title', title,
				'changed', '["parent","advances"]'::jsonb, 'parent', parent_key), false
			from issues where key = '`+step.issue+`'`)
		var changes []map[string]string
		var text string
		if err := database.Pool.QueryRow(ctx, `
			select f.payload->'changes', f.payload->>'text' from events f
			where f.type = 'controller.feed' and f.project_key = 'ON'
				and (f.payload->'write'->>'event_id')::bigint = (select s.id from events s where s.issue_key = $1 and s.seq = 2)`,
			step.issue).Scan(&changes, &text); err != nil {
			t.Fatalf("%s: read the feed: %v", step.what, err)
		}
		if !slices.EqualFunc(changes, step.changes, maps.Equal) {
			t.Errorf("%s: the feed holds the changes %v, want %v", step.what, changes, step.changes)
		}
		if text != step.text {
			t.Errorf("%s: the feed says %q, want %q", step.what, text, step.text)
		}
	}
}
