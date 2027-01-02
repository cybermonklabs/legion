//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestRequestWritesResolveHiddenAncestorsAndDescendants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "seed hidden inheritance", `update issues set parent_key = null, priority = 1, repo = 'example/hidden' where key = 'PRIV-1'; insert into issues (key, project_key, number, title, parent_key, created_by, rank) values ('PRIV-2', 'PRIV', 2, 'Hidden descendant', 'PUB-1', '{"kind":"user","id":"alice"}', '00000003')`)
	request, err := openRequestPoolAtItsShare(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	if _, err := request.Exec(viewer, `update issues set parent_key = 'PRIV-1' where key = 'PUB-1'`); err != nil {
		t.Fatal(err)
	}
	var keys []string
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(issue_key order by issue_key), '{}') from issue_resolved where priority = 1 and priority_source = 'PRIV-1'`).Scan(&keys); err != nil || !slices.Equal(keys, []string{"PRIV-2", "PUB-1"}) {
		t.Fatalf("inherited projection keys=%v: %v", keys, err)
	}
	if _, err := request.Exec(viewer, `update issues set priority = 2, repo = 'example/visible' where key = 'PUB-1'`); err != nil {
		t.Fatal(err)
	}
	var priority int
	var source string
	if err := system.Pool.QueryRow(ctx, `select priority, priority_source from issue_resolved where issue_key = 'PRIV-2'`).Scan(&priority, &source); err != nil || priority != 2 || source != "PUB-1" {
		t.Fatalf("hidden descendant priority=%d source=%s: %v", priority, source, err)
	}
	policyIssueKeys(t, viewer, request, []string{"PUB-1"})
}

func TestRequestPriorityWritesKeepHiddenMemberships(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "seed inherited priority", `update issues set parent_key = null where key = 'PRIV-1'; update issues set parent_key = 'PRIV-1' where key = 'PUB-1'; insert into issues (key, project_key, number, title, parent_key, created_by, rank) values ('PRIV-2', 'PRIV', 2, 'Hidden descendant', 'PUB-1', '{"kind":"user","id":"alice"}', '00000003'); insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('issue', 'PRIV-1', 'advances', 'priority', 'inherited', now(), '{"kind":"user","id":"alice"}', 0, true)`)
	request, err := openRequestPoolAtItsShare(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	for _, asserted := range []bool{true, false} {
		if _, err := request.Exec(viewer, `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('issue', 'PUB-1', 'advances', 'priority', 'written', now(), '{"kind":"user","id":"alice"}', 0, $1)`, asserted); err != nil {
			t.Fatal(err)
		}
		var keys []string
		if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(issue_key order by issue_key), '{}') from priority_members where priority_id = 'written'`).Scan(&keys); err != nil {
			t.Fatal(err)
		}
		var want []string
		if asserted {
			want = []string{"PRIV-2", "PUB-1"}
		}
		if !slices.Equal(keys, want) {
			t.Fatalf("priority assertion=%t keys=%v want=%v", asserted, keys, want)
		}
	}
}

func holdProjectionRows(t *testing.T, system *Store, table, project string) {
	t.Helper()
	name := pgx.Identifier{table}.Sanitize()
	for _, statement := range []string{
		`alter table ` + name + ` enable row level security`,
		`create policy projection_viewer on ` + name + ` to dispatch_app using (
			(` + project + `) = any((select dispatch_viewer_projects())::text[])
			or ((` + project + `) is null and (select dispatch_viewer_open())))
			with check ((` + project + `) = any((select dispatch_viewer_projects())::text[])
				or ((` + project + `) is null and (select dispatch_viewer_open())))`,
	} {
		execFixture(t, context.Background(), system, "install the projection policy", statement)
	}
}

func openRequestProjectionStore(t *testing.T) (*Store, *Pool, context.Context) {
	t.Helper()
	ctx := context.Background()
	system := openTestStore(t)
	execFixture(t, ctx, system, "seed the projection projects", `
		insert into projects (key, name, default_assignee) values
			('PUB', 'Visible projections', 'alice@example.com'),
			('PRIV', 'Hidden projections', 'alice@example.com')`)
	execFixture(t, ctx, system, "seed the projection issue chains", `
		insert into issues (key, project_key, number, title, parent_key, priority, repo, created_by, rank) values
			('PRIV-1', 'PRIV', 1, 'Hidden ancestor', null, 1, 'example/hidden', '{"kind":"user","id":"alice"}', '00000001'),
			('PUB-1', 'PUB', 1, 'Visible root', null, null, null, '{"kind":"user","id":"alice"}', '00000002'),
			('PUB-2', 'PUB', 2, 'Visible blocker', null, null, null, '{"kind":"user","id":"alice"}', '00000003'),
			('PRIV-2', 'PRIV', 2, 'Hidden descendant', 'PUB-1', null, null, '{"kind":"user","id":"alice"}', '00000004'),
			('PUB-3', 'PUB', 3, 'Visible descendant', 'PRIV-2', null, null, '{"kind":"user","id":"alice"}', '00000005')`)
	execFixture(t, ctx, system, "seed the ancestor priorities", `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('issue', 'PRIV-1', 'advances', 'priority', 'hidden-priority', now(), '{"kind":"user","id":"alice"}', 0, true),
			('issue', 'PUB-1', 'advances', 'priority', 'visible-priority', now(), '{"kind":"user","id":"alice"}', 0, true)`)
	for _, policy := range [][2]string{
		{"projects", "key"},
		{"issues", "project_key"},
		{"issue_resolved", `substring(issue_key from '^(.*)-[0-9]+$')`},
		{"priority_members", "project_key"},
		{"priority_tuples", `case when from_kind = 'issue' then substring(from_id from '^(.*)-[0-9]+$') end`},
		{"issue_components", `substring(issue_key from '^(.*)-[0-9]+$')`},
		{"issue_links", `substring(issue_key from '^(.*)-[0-9]+$')`},
		{"project_rank_orders", "project_key"},
		{"events", `coalesce(project_key, substring(issue_key from '^(.*)-[0-9]+$'))`},
	} {
		holdProjectionRows(t, system, policy[0], policy[1])
	}
	turnRowSecurityOnForTest(t, system)
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the projection request pool: %v", err)
	}
	return system, request, WithViewer(ctx, Viewer{Person: "alice@example.com", HeldTo: "PUB", Sees: []string{"PUB"}})
}

func requireProjectionKeys(t *testing.T, ctx context.Context, q Queryer, statement string, want []string) {
	t.Helper()
	var got []string
	if err := q.QueryRow(ctx, statement).Scan(&got); err != nil {
		t.Fatalf("read projection keys: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("projection keys = %v, want %v", got, want)
	}
}

// TestRequestWritesKeepDeliveryRankRevisions catches a projection's owner identity escaping
// into the request or interfering with the invoker-run revision triggers.
func TestRequestWritesKeepDeliveryRankRevisions(t *testing.T) {
	t.Parallel()
	system, request, viewer := openRequestProjectionStore(t)
	ctx := context.Background()
	for _, statement := range []string{
		`update issues set priority = 2 where key = 'PUB-1'`,
		`insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PUB-2')`,
		`delete from issue_links where issue_key = 'PUB-1' and kind = 'blocked_by' and target_key = 'PUB-2'`,
		`insert into project_rank_orders (project_key, rank_order) values ('PUB', 'one_board_order')`,
		`update projects set visibility = 'private' where key = 'PUB'`,
	} {
		if _, err := request.Exec(viewer, statement); err != nil {
			t.Fatalf("request revision write %s: %v", statement, err)
		}
	}
	var issue, project, hiddenIssue, hiddenProject int64
	if err := system.Pool.QueryRow(ctx, `select `+IssueRankRevisionOf("'PUB-1'")+`, `+ProjectRankRevisionOf("'PUB'")+`, `+
		IssueRankRevisionOf("'PRIV-1'")+`, `+ProjectRankRevisionOf("'PRIV'")).Scan(&issue, &project, &hiddenIssue, &hiddenProject); err != nil {
		t.Fatal(err)
	}
	if issue != 3 || project != 2 || hiddenIssue != 0 || hiddenProject != 0 {
		t.Fatalf("revisions: visible issue=%d project=%d hidden issue=%d project=%d; want 3, 2, 0, 0", issue, project, hiddenIssue, hiddenProject)
	}
	var role string
	if err := request.QueryRow(viewer, `select current_user::text`).Scan(&role); err != nil || role != RequestRole {
		t.Fatalf("the next statement runs as %q, %v; want %s", role, err, RequestRole)
	}
	if tag, err := request.Exec(viewer, `update issues set rank = '00000009' where key = 'PRIV-1'`); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("a revision write reached the hidden issue: rows=%d, %v", tag.RowsAffected(), err)
	}
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(key order by key), '{}') from projects`, []string{"PUB"})
}

// TestRequestEventsKeepAHiddenSessionTitle catches the upsert losing a title that the writer
// cannot read, without exposing that title in the event's returned row or the following read.
func TestRequestEventsKeepAHiddenSessionTitle(t *testing.T) {
	t.Parallel()
	system, request, viewer := openRequestProjectionStore(t)
	ctx := context.Background()
	execFixture(t, ctx, system, "seed a title hidden from its next writer", `insert into session_titles (session_id, title, titled_at, writer_actor)
		values ('hidden-title-session', 'Hidden title', '2026-12-25 11:00:00+00', '{"kind":"user","id":"alice","project":"PRIV"}')`)
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(session_id order by session_id), '{}') from session_titles`, nil)
	var key string
	if err := request.QueryRow(viewer, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('PUB-1', 1, 'comment.created', $1::jsonb, '{}', false, '2026-12-25 10:00:00+00') returning issue_key`,
		sessionActor("hidden-title-session", "Earlier title")).Scan(&key); err != nil || key != "PUB-1" {
		t.Fatalf("append the visible issue's earlier titled event: key=%q, %v", key, err)
	}
	var title string
	if err := system.Pool.QueryRow(ctx, `select title from session_titles where session_id = 'hidden-title-session'`).Scan(&title); err != nil || title != "Hidden title" {
		t.Fatalf("the owner's stored title after earlier event = %q, %v; want Hidden title", title, err)
	}
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(session_id order by session_id), '{}') from session_titles`, nil)
	if err := request.QueryRow(viewer, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('PUB-1', 2, 'comment.created', $1::jsonb, '{}', false, '2026-12-25 12:00:00+00') returning issue_key`,
		sessionActor("hidden-title-session", "Updated title")).Scan(&key); err != nil || key != "PUB-1" {
		t.Fatalf("append the visible issue's newer titled event: key=%q, %v", key, err)
	}
	if err := system.Pool.QueryRow(ctx, `select title from session_titles where session_id = 'hidden-title-session'`).Scan(&title); err != nil || title != "Updated title" {
		t.Fatalf("the owner's stored title = %q, %v; want Updated title", title, err)
	}
	if _, err := request.Exec(viewer, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('PRIV-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false)`); !refusedByPolicy(err) {
		t.Fatalf("an event on the hidden issue answered %v, want SQLSTATE 42501", err)
	}
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(session_id order by session_id), '{}') from session_titles`, nil)
	execFixture(t, ctx, system, "tie the session to its reader", `insert into session_owners (session_id, login) values ('hidden-title-session', 'alice@example.com')`)
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(session_id order by session_id), '{}') from session_titles`, []string{"hidden-title-session"})
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(distinct issue_key order by issue_key), '{}') from events`, []string{"PUB-1"})
}
