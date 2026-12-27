package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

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

// TestRequestWritesResolveHiddenAncestorsAndDescendants catches a recompute that reads only
// its writer's projects, losing inherited values or leaving hidden descendants stale.
func TestRequestWritesResolveHiddenAncestorsAndDescendants(t *testing.T) {
	t.Parallel()
	system, request, viewer := openRequestProjectionStore(t)
	ctx := context.Background()
	var key string
	if err := request.QueryRow(viewer, `update issues set parent_key = 'PRIV-1' where key = 'PUB-1' returning key`).Scan(&key); err != nil || key != "PUB-1" {
		t.Fatalf("reparent the visible issue: key=%q, %v", key, err)
	}
	requireProjectionKeys(t, ctx, system.Pool, `select coalesce(array_agg(issue_key order by issue_key), '{}')
		from issue_resolved where priority = 1 and priority_source = 'PRIV-1' and repo is null and not repo_too_deep`,
		[]string{"PRIV-2", "PUB-1", "PUB-3"})
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(issue_key order by issue_key), '{}') from issue_resolved`,
		[]string{"PUB-1", "PUB-2", "PUB-3"})
	if err := request.QueryRow(viewer, `update issues set priority = 2, repo = 'example/visible' where key = 'PUB-1' returning key`).Scan(&key); err != nil || key != "PUB-1" {
		t.Fatalf("change the visible ancestor's resolved values: key=%q, %v", key, err)
	}
	requireProjectionKeys(t, ctx, system.Pool, `select coalesce(array_agg(issue_key order by issue_key), '{}')
		from issue_resolved where priority = 2 and priority_source = 'PUB-1' and repo is null`,
		[]string{"PRIV-2", "PUB-3"})
	var repo string
	var priority int
	var source *string
	if err := system.Pool.QueryRow(ctx, `select repo, priority, priority_source from issue_resolved where issue_key = 'PUB-1'`).Scan(&repo, &priority, &source); err != nil || repo != "example/visible" || priority != 2 || source != nil {
		t.Fatalf("the owner's visible root stores repo=%q priority=%d source=%v, %v", repo, priority, source, err)
	}
	if err := request.QueryRow(viewer, `insert into issue_components (issue_key, mode, reason)
		values ('PUB-1', 'none', 'No component applies') returning issue_key`).Scan(&key); err != nil || key != "PUB-1" {
		t.Fatalf("attach the visible component owner: key=%q, %v", key, err)
	}
	requireProjectionKeys(t, ctx, system.Pool, `select coalesce(array_agg(issue_key order by issue_key), '{}')
		from issue_resolved where component_owner = 'PUB-1'`, []string{"PUB-1"})
	if tag, err := request.Exec(viewer, `update issues set priority = 0 where key = 'PRIV-1'`); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("a request changed the hidden ancestor: rows=%d, %v", tag.RowsAffected(), err)
	}
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(key order by key), '{}') from issues`,
		[]string{"PUB-1", "PUB-2", "PUB-3"})
}

// TestRequestPriorityWritesKeepHiddenMemberships catches inheritance or retraction computed
// over only visible issues, including a visible descendant reached through a hidden issue.
func TestRequestPriorityWritesKeepHiddenMemberships(t *testing.T) {
	t.Parallel()
	system, request, viewer := openRequestProjectionStore(t)
	ctx := context.Background()
	var key string
	if err := request.QueryRow(viewer, `update issues set parent_key = 'PRIV-1' where key = 'PUB-1' returning key`).Scan(&key); err != nil || key != "PUB-1" {
		t.Fatalf("reparent the visible priority member: key=%q, %v", key, err)
	}
	requireProjectionKeys(t, ctx, system.Pool, `select coalesce(array_agg(issue_key order by issue_key), '{}')
		from priority_members where priority_id = 'hidden-priority' and inherited and not own`,
		[]string{"PRIV-2", "PUB-1", "PUB-3"})
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(distinct issue_key order by issue_key), '{}') from priority_members`,
		[]string{"PUB-1", "PUB-3"})
	for _, asserted := range []bool{true, false} {
		if err := request.QueryRow(viewer, `
			insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('issue', 'PUB-1', 'advances', 'priority', 'request-priority', now(), '{"kind":"user","id":"alice"}', 0, $1)
			returning from_id`, asserted).Scan(&key); err != nil || key != "PUB-1" {
			t.Fatalf("write the visible priority assertion %t: key=%q, %v", asserted, key, err)
		}
		want := []string{"PRIV-2", "PUB-1", "PUB-3"}
		if !asserted {
			want = nil
		}
		requireProjectionKeys(t, ctx, system.Pool, `select coalesce(array_agg(issue_key order by issue_key), '{}')
			from priority_members where priority_id = 'request-priority'`, want)
	}
	if err := request.QueryRow(viewer, `update issues set status = 'in_progress', rank = '00000009',
		last_seq = 7, last_event_at = '2026-12-25 12:00:00+00', last_event_at_seq = 7
		where key = 'PUB-1' returning key`).Scan(&key); err != nil || key != "PUB-1" {
		t.Fatalf("write the visible member's stored fields: key=%q, %v", key, err)
	}
	var held, stale int
	if err := system.Pool.QueryRow(ctx, `select count(*), count(*) filter (where
		(project_key, status, rank, last_seq, last_event_at, last_event_at_seq)
		is distinct from ('PUB', 'in_progress', '00000009', 7, '2026-12-25 12:00:00+00'::timestamptz, 7::bigint))
		from priority_members where issue_key = 'PUB-1'`).Scan(&held, &stale); err != nil || held != 2 || stale != 0 {
		t.Fatalf("the visible member has %d projection rows, %d stale, %v; want two current rows", held, stale, err)
	}
	if _, err := request.Exec(viewer, `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'PRIV-1', 'advances', 'priority', 'refused-priority', now(), '{"kind":"user","id":"alice"}', 0, true)`); !refusedByPolicy(err) {
		t.Fatalf("an assertion on the hidden ancestor answered %v, want SQLSTATE 42501", err)
	}
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(distinct issue_key order by issue_key), '{}') from priority_members`,
		[]string{"PUB-1", "PUB-3"})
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
// cannot read, and a read that shows a writer more of the session's title than the writer wrote.
func TestRequestEventsKeepAHiddenSessionTitle(t *testing.T) {
	t.Parallel()
	system, request, viewer := openRequestProjectionStore(t)
	ctx := context.Background()
<<<<<<< 05a4f6ee
	execFixture(t, ctx, system, "seed a title hidden from its next writer", `insert into session_titles (session_id, title, titled_at, writer_actor)
		values ('hidden-title-session', 'Hidden title', '2026-12-25 11:00:00+00',
			'{"kind":"session","id":"hidden-title-session","project":"PRIV"}')`)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	execFixture(t, ctx, system, "give the title its stored project", `alter table session_titles add column project_key text`)
	execFixture(t, ctx, system, "seed a title hidden from its next writer", `insert into session_titles (session_id, title, titled_at, project_key)
		values ('hidden-title-session', 'Hidden title', '2026-12-25 11:00:00+00', 'PRIV')`)
	holdProjectionRows(t, system, "session_titles", "project_key")
=======
	execFixture(t, ctx, system, "seed a title hidden from its next writer", `insert into session_titles (session_id, title, titled_at, writer_actor)
		values ('hidden-title-session', 'Hidden title', '2026-12-25 11:00:00+00', '{"kind":"user","id":"alice","project":"PRIV"}')`)
>>>>>>> origin/legion/i19-e812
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
<<<<<<< 05a4f6ee
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(title order by title), '{}') from session_titles`, []string{"Updated title"})
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(session_id order by session_id), '{}') from session_titles`, nil)
=======
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(session_id order by session_id), '{}') from session_titles`, []string{"hidden-title-session"})
>>>>>>> origin/legion/i19-e812
	requireProjectionKeys(t, viewer, request, `select coalesce(array_agg(distinct issue_key order by issue_key), '{}') from events`, []string{"PUB-1"})
}

// TestProjectionMaintenanceIsClosedToTheReadLogin catches an EXECUTE grant that lets a read
// login change stored state through an owner-run function.
func TestProjectionMaintenanceIsClosedToTheReadLogin(t *testing.T) {
	t.Parallel()
	system := openTestStore(t)
	ctx := context.Background()
	for _, function := range []struct {
		signature string
		request   bool
	}{
		{"public.priority_members_recompute(text[],text,boolean)", true},
		{"public.issue_resolved_recompute(text[],boolean)", true},
<<<<<<< 05a4f6ee
		{"public.dispatch_issue_inheritance(text[],timestamptz)", false},
		{"public.dispatch_issue_inherited_values(text[],timestamptz)", true},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		{"public.dispatch_issue_inheritance(text[],timestamptz)", true},
=======
		{"public.dispatch_issue_inheritance(text[],timestamptz)", false},
		{"public.dispatch_issue_inherited_values(text[],timestamptz)", true},
		{"public.dispatch_issue_search_keys(tsquery,text,bigint)", true},
		{"public.dispatch_privacy_active()", true},
		{"public.dispatch_viewer_projects()", true},
>>>>>>> origin/legion/i19-e812
		{"public.events_session_title()", false},
	} {
		var public, reader, request bool
		if err := system.Pool.QueryRow(ctx, `select
			has_function_privilege('public'::name, $1::regprocedure, 'EXECUTE'),
			has_function_privilege($2::name, $1::regprocedure, 'EXECUTE'),
			has_function_privilege($3::name, $1::regprocedure, 'EXECUTE')`, function.signature, LimitedReaderRole, RequestRole).Scan(&public, &reader, &request); err != nil {
			t.Fatal(err)
		}
		if public || reader || request != function.request {
			t.Errorf("%s EXECUTE: PUBLIC=%t read login=%t request=%t; want false, false, %t", function.signature, public, reader, request, function.request)
		}
	}
	for _, statement := range []string{
		`select public.priority_members_recompute(array['NONE-1'], null, false)`,
		`select public.issue_resolved_recompute(array['NONE-1'], false)`,
		`select * from public.dispatch_issue_inheritance(array['NONE-1'])`,
		`select * from public.dispatch_issue_inherited_values(array['NONE-1'])`,
		`select * from public.dispatch_issue_search_keys('none'::tsquery)`,
		`select public.dispatch_viewer_projects()`,
	} {
		tx, err := system.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		login := "rls_read_login_" + randomDatabaseSuffix(t)
		for _, step := range []string{
			`create role ` + login + ` nologin`,
			`grant ` + LimitedReaderRole + ` to ` + login,
			`grant ` + login + ` to current_user with set true, inherit false`,
			`set local role ` + login,
		} {
			if _, err := tx.Exec(ctx, step); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("run as a member of the read login's role: %s: %v", step, err)
			}
		}
		_, denied := tx.Exec(ctx, statement)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if !refusedByPolicy(denied) {
			t.Errorf("the read login ran %s: %v; want SQLSTATE 42501", statement, denied)
		}
	}
}
