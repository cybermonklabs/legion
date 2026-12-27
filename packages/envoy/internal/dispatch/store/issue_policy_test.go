package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func seedIssuePolicy(t *testing.T, system *Store) {
	t.Helper()
	ctx := context.Background()
	execFixture(t, ctx, system, "seed policy projects", `insert into projects (key, name, default_assignee, visibility) values ('PUB', 'Public', 'alice@example.com', 'public'), ('PRIV', 'Private', 'alice@example.com', 'private')`)
	execFixture(t, ctx, system, "seed policy issues", `insert into issues (key, project_key, number, title, parent_key, created_by, rank) values ('PUB-1', 'PUB', 1, 'Visible', null, '{"kind":"user","id":"alice"}', '00000001'), ('PRIV-1', 'PRIV', 1, 'Hidden', 'PUB-1', '{"kind":"user","id":"alice"}', '00000002')`)
}

func policyIssueKeys(t *testing.T, ctx context.Context, q Queryer, want []string) {
	t.Helper()
	var got []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(key order by key), '{}') from issues`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unfiltered issues=%v, want %v", got, want)
	}
}

func TestIssuePolicyEnforcesUnfilteredReadsAndWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	outsider := WithViewer(ctx, Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true})
	member := WithViewer(ctx, Viewer{Person: "member@example.com", Sees: []string{"PUB", "PRIV"}})
	policyIssueKeys(t, outsider, request, []string{"PUB-1"})
	policyIssueKeys(t, member, request, []string{"PRIV-1", "PUB-1"})
	policyIssueKeys(t, WithViewer(ctx, Viewer{}), request, nil)
	policyIssueKeys(t, ctx, request.pool, nil)
	for _, statement := range []string{`update issues set title = 'Disclosed' where key = 'PRIV-1'`, `delete from issues where key = 'PRIV-1'`} {
		if tag, err := request.Exec(outsider, statement); err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("hidden DML rows=%d: %v", tag.RowsAffected(), err)
		}
	}
	for _, statement := range []string{
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PRIV-2', 'PRIV', 2, 'Denied', '{"kind":"user","id":"alice"}', '00000003')`,
		`update issues set project_key = 'PRIV' where key = 'PUB-1'`,
	} {
		if _, err := request.Exec(outsider, statement); !refusedByPolicy(err) {
			t.Fatalf("WITH CHECK allowed %s: %v", statement, err)
		}
	}
	policyIssueKeys(t, ctx, system.Pool, []string{"PRIV-1", "PUB-1"})
	for _, row := range []struct {
		ctx  context.Context
		want int
	}{{outsider, 0}, {member, 1}} {
		var edges int
		if err := request.QueryRow(row.ctx, `select count(*) from graph_edges where from_kind = 'issue' and from_id = 'PRIV-1' and kind = 'child_of'`).Scan(&edges); err != nil || edges != row.want {
			t.Fatalf("hidden child_of edges=%d, want %d: %v", edges, row.want, err)
		}
	}
	if _, err := request.Exec(outsider, `insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-2', 'PUB', 2, 'Allowed', '{"kind":"user","id":"alice"}', '00000003')`); err != nil {
		t.Fatal(err)
	}
	if tag, err := request.Exec(outsider, `delete from issues where key = 'PUB-2'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("authorized delete: %v, %v", tag, err)
	}
	t.Run("other read and export logins retain reads", func(t *testing.T) {
		for _, kind := range []string{"read", "export"} {
			tx, err := system.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			role := "issue_" + kind + "_" + randomDatabaseSuffix(t)
			for _, statement := range []string{`create role ` + role + ` nologin nosuperuser nobypassrls`, `grant usage on schema public to ` + role, `grant select on issues to ` + role, `grant ` + role + ` to current_user with set true, inherit false`, `set local role ` + role} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					_ = tx.Rollback(ctx)
					t.Fatal(err)
				}
			}
			policyIssueKeys(t, ctx, tx, []string{"PRIV-1", "PUB-1"})
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestIssuePolicyKeepsOwnerLoginSQLWorkingBesideRequestRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	tx, err := system.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	role := "previous_owner_" + randomDatabaseSuffix(t)
	for _, statement := range []string{`create role ` + role + ` nologin nosuperuser nobypassrls`, `grant usage, create on schema public to ` + role, `grant select, insert, update, delete on all tables in schema public to ` + role, `grant usage, select, update on all sequences in schema public to ` + role, `grant execute on function public.priority_members_recompute(text[],text,boolean), public.issue_resolved_recompute(text[],boolean) to ` + role, `grant ` + role + ` to current_user with set true, inherit false`, `alter table issues owner to ` + role, `set local role ` + role} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var superuser, bypass, owner bool
	if err := tx.QueryRow(ctx, `select r.rolsuper, r.rolbypassrls, r.oid = c.relowner from pg_roles r cross join pg_class c where r.rolname = current_user and c.oid = 'issues'::regclass`).Scan(&superuser, &bypass, &owner); err != nil || superuser || bypass || !owner {
		t.Fatalf("previous role super=%t bypass=%t owner=%t: %v", superuser, bypass, owner, err)
	}
	policyIssueKeys(t, ctx, tx, []string{"PRIV-1", "PUB-1"})
	if tag, err := tx.Exec(ctx, `update issues set title = 'Previous build still writes' where key = 'PRIV-1'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("previous build update: %v %v", tag, err)
	}
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if err := SetViewer(ctx, tx, Viewer{Sees: []string{"PUB"}}); err != nil {
		t.Fatal(err)
	}
	policyIssueKeys(t, ctx, tx, []string{"PUB-1"})
	if err := tx.QueryRow(ctx, `select key from issues where key = 'PRIV-1'`).Scan(new(string)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("new role exposed hidden row: %v", err)
	}
}

func TestIssueInheritanceFunctionWalksHiddenAncestorsOnlyForVisibleSubjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "seed inheritance chain", `
		update issues set parent_key = null, priority = 1, repo = 'example/hidden' where key = 'PRIV-1';
		update issues set parent_key = 'PRIV-1', priority = null, repo = null where key = 'PUB-1';
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('PRIV-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"priority":3,"repo":"example/hidden-cut"}', false, '2026-12-25 10:00:00+00'),
			('PUB-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"PRIV-1"}', false, '2026-12-25 10:00:00+00'),
			('PRIV-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"priority":2,"repo":"example/hidden-after"}', false, '2026-12-25 12:00:00+00')`)
	execFixture(t, ctx, system, "seed inherited advances", `
		insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
			('priority', 'inherited-goal', 'priority', 'project', 'live', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0),
			('priority', 'own-goal', 'priority', 'project', 'live', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0),
			('priority', 'old-goal', 'priority', 'project', 'gone', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('priority', 'inherited-goal', 'state', 'value', 'live', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('priority', 'own-goal', 'state', 'value', 'live', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('priority', 'old-goal', 'state', 'value', 'live', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('issue', 'PRIV-1', 'advances', 'priority', 'inherited-goal', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('issue', 'PRIV-1', 'advances', 'priority', 'old-goal', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('issue', 'PUB-1', 'advances', 'priority', 'inherited-goal', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('issue', 'PUB-1', 'advances', 'priority', 'own-goal', '2026-12-25 10:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('priority', 'old-goal', 'state', 'value', 'gone', '2026-12-25 12:00:00+00', '{"kind":"user","id":"alice"}', 0, true),
			('issue', 'PUB-1', 'advances', 'priority', 'own-goal', '2026-12-25 12:00:00+00', '{"kind":"user","id":"alice"}', 0, false)`)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	outsider := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	member := WithViewer(ctx, Viewer{Sees: []string{"PUB", "PRIV"}})
	for _, viewer := range []context.Context{outsider, member, WithViewer(ctx, Viewer{})} {
		for _, statement := range []string{
			`select * from dispatch_issue_inheritance(array['PUB-1', 'PRIV-1'])`,
			`select key, parent_key, project_key, priority, repo from dispatch_issue_inheritance(array['PUB-1'], '2026-12-25 11:00:00+00'::timestamptz)`,
		} {
			if _, err := request.Exec(viewer, statement); !refusedByPolicy(err) {
				t.Fatalf("request role read raw inheritance with %s: %v", statement, err)
			}
		}
	}
	const derived = `select coalesce(array_agg(issue_key order by issue_key), '{}'),
		max(priority), max(priority_source)
		from dispatch_issue_inherited_values(array['PUB-1', 'PRIV-1'], $1::timestamptz)`
	for _, test := range []struct {
		name     string
		viewer   context.Context
		cut      *string
		keys     []string
		priority int16
		source   *string
	}{
		{"present outsider", outsider, nil, []string{"PUB-1"}, 1, nil},
		{"historical outsider", outsider, new("2026-12-25 11:00:00+00"), []string{"PUB-1"}, 3, nil},
		{"present member", member, nil, []string{"PRIV-1", "PUB-1"}, 1, new("PRIV-1")},
		{"historical member", member, new("2026-12-25 11:00:00+00"), []string{"PRIV-1", "PUB-1"}, 3, new("PRIV-1")},
	} {
		t.Run(test.name, func(t *testing.T) {
			var keys []string
			var priority int16
			var source *string
			if err := request.QueryRow(test.viewer, derived, test.cut).Scan(&keys, &priority, &source); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(keys, test.keys) || priority != test.priority ||
				(source == nil) != (test.source == nil) || source != nil && *source != *test.source {
				t.Fatalf("derived keys=%v priority=%d source=%v, want %v/%d/%v", keys, priority, source, test.keys, test.priority, test.source)
			}
		})
	}
	for _, test := range []struct {
		cut                     *string
		ids, inherited, origins []string
	}{
		{nil, []string{"inherited-goal"}, []string{"inherited-goal"}, []string{}},
		{new("2026-12-25 11:00:00+00"), []string{"inherited-goal", "own-goal"}, []string{"inherited-goal", "old-goal"}, []string{"own-goal"}},
	} {
		var ids, inherited, origins []string
		var revision, wantRevision int64
		if err := request.QueryRow(outsider, `select ids, revision, inherited, origins
			from dispatch_issue_inherited_values(array['PUB-1'], $1::timestamptz)`, test.cut).
			Scan(&ids, &revision, &inherited, &origins); err != nil {
			t.Fatal(err)
		}
		if err := system.Pool.QueryRow(ctx, `select max(seq) from priority_tuples
			where from_kind='issue' and from_id='PUB-1' and kind='advances' and to_kind='priority'
				and ($1::timestamptz is null or at <= $1)`, test.cut).Scan(&wantRevision); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids, test.ids) || !slices.Equal(inherited, test.inherited) ||
			!slices.Equal(origins, test.origins) || revision != wantRevision {
			t.Fatalf("derived advances ids=%v inherited=%v origins=%v revision=%d, want %v/%v/%v/%d",
				ids, inherited, origins, revision, test.ids, test.inherited, test.origins, wantRevision)
		}
	}
	var fields []string
	if err := request.QueryRow(outsider, `select array_agg(field order by field)
		from dispatch_issue_inherited_values(array['PUB-1']) d
		cross join lateral jsonb_object_keys(to_jsonb(d)) field`).Scan(&fields); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fields, []string{"ids", "inherited", "issue_key", "origins", "priority", "priority_source", "revision"}) {
		t.Fatalf("derived inheritance exposes unexpected fields: %v", fields)
	}
	for _, viewer := range []context.Context{WithViewer(ctx, Viewer{}), WithViewer(ctx, Viewer{Session: "session-without-projects"})} {
		var count int
		if err := request.QueryRow(viewer, `select count(*) from dispatch_issue_inherited_values(array['PUB-1', 'PRIV-1'])`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("ungranted derived rows=%d: %v", count, err)
		}
	}
	var unsetCount int
	if err := request.pool.QueryRow(ctx, `select count(*) from dispatch_issue_inherited_values(array['PUB-1', 'PRIV-1'])`).Scan(&unsetCount); err != nil || unsetCount != 0 {
		t.Fatalf("unset viewer returned %d derived rows: %v", unsetCount, err)
	}
	login, err := system.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer login.Rollback(ctx)
	if _, err := login.Exec(ctx, `set local session authorization dispatch_app`); err != nil {
		t.Fatal(err)
	}
	for _, sees := range []string{"", "PUB"} {
		var role string
		var requests bool
		var keys, issues []string
		var source *string
		if err := login.QueryRow(ctx, `select set_config('dispatch.viewer_sees', $1, true), current_setting('role'), dispatch_request_role(),
			(select coalesce(array_agg(key order by key), '{}') from issues)`, sees).Scan(new(string), &role, &requests, &issues); err != nil {
			t.Fatal(err)
		}
		for _, cut := range []*string{nil, new("2026-12-25 11:00:00+00")} {
			if err := login.QueryRow(ctx, `select coalesce(array_agg(issue_key order by issue_key), '{}'), max(priority_source)
				from dispatch_issue_inherited_values(array['PUB-1', 'PRIV-1'], $1::timestamptz)`, cut).Scan(&keys, &source); err != nil {
				t.Fatal(err)
			}
			want := []string{}
			if sees != "" {
				want = []string{"PUB-1"}
			}
			if role != "none" || !requests || source != nil || !slices.Equal(keys, want) || !slices.Equal(issues, want) {
				t.Fatalf("a dispatch_app login seeing %q (role %s, request %t) read issues %v and inherited values of %v from %v, want %v",
					sees, role, requests, issues, keys, source, want)
			}
		}
	}
	if err := login.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, subjects := range []string{"PRIV-1", "NONE-1"} {
		var count int
		if err := request.QueryRow(outsider, `select count(*) from dispatch_issue_inherited_values(array[$1::text])`, subjects).Scan(&count); err != nil || count != 0 {
			t.Fatalf("unreadable subject %s returned %d rows: %v", subjects, count, err)
		}
	}
	var ownerKeys []string
	var ancestorPriority int16
	var ancestorRepo string
	if err := system.Pool.QueryRow(ctx, `select array_agg(key order by depth),
		max(priority) filter (where depth = 1), max(repo) filter (where depth = 1)
		from dispatch_issue_inheritance(array['PUB-1'])`).Scan(&ownerKeys, &ancestorPriority, &ancestorRepo); err != nil ||
		!slices.Equal(ownerKeys, []string{"PUB-1", "PRIV-1"}) || ancestorPriority != 1 || ancestorRepo != "example/hidden" {
		t.Fatalf("owner inheritance keys=%v priority=%d repo=%q: %v", ownerKeys, ancestorPriority, ancestorRepo, err)
	}
	if err := system.Pool.QueryRow(ctx, `select max(priority) filter (where depth = 1), max(repo) filter (where depth = 1)
		from dispatch_issue_inheritance(array['PUB-1'], '2026-12-25 11:00:00+00'::timestamptz)`).Scan(&ancestorPriority, &ancestorRepo); err != nil ||
		ancestorPriority != 3 || ancestorRepo != "example/hidden-cut" {
		t.Fatalf("owner cut inheritance priority=%d repo=%q: %v", ancestorPriority, ancestorRepo, err)
	}
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(key order by depth), '{}') from dispatch_issue_inheritance(array['PRIV-1'])`).Scan(&ownerKeys); err != nil || !slices.Equal(ownerKeys, []string{"PRIV-1"}) {
		t.Fatalf("system pool seed keys=%v: %v", ownerKeys, err)
	}
}

func TestAnOpenViewerSeesEveryProjectOnlyWhileNoneIsPrivate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(project, visibility string) {
		t.Helper()
		execFixture(t, ctx, system, "make "+visibility+" project "+project, `
			insert into projects (key, name, default_assignee, visibility) values ('`+project+`', '`+project+`', 'alice@example.com', '`+visibility+`');
			insert into issues (key, project_key, number, title, created_by, rank) values ('`+project+`-1', '`+project+`', 1, 'An issue', '{"kind":"user","id":"alice"}', 'V')`)
	}
	seed("OLD", "public")
	open := WithViewer(ctx, Viewer{Person: "member@example.com", Sees: []string{"OLD"}, Open: true})
	unknown := WithViewer(ctx, Viewer{Person: "unknown@example.com", Open: true})
	limited := WithViewer(ctx, Viewer{Person: "limited@example.com", Sees: []string{"OLD"}})
	snapshot, err := request.BeginTx(open, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	policyIssueKeys(t, open, snapshot, []string{"OLD-1"})

	seed("NEWER", "public")
	policyIssueKeys(t, open, request, []string{"NEWER-1", "OLD-1"})
	policyIssueKeys(t, unknown, request, []string{"NEWER-1", "OLD-1"})
	policyIssueKeys(t, limited, request, []string{"OLD-1"})
	policyIssueKeys(t, open, snapshot, []string{"OLD-1"})
	if tag, err := request.Exec(open, `update issues set title = 'Written' where key = 'NEWER-1'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("an open viewer's write in the newer project = %d rows: %v", tag.RowsAffected(), err)
	}
	own, err := request.Begin(open)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = own.Rollback(ctx) }()
	if _, err := own.Exec(open, `insert into projects (key, name, default_assignee) values ('OWN', 'Own', 'alice@example.com')`); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Exec(open, `insert into issues (key, project_key, number, title, created_by, rank) values ('OWN-1', 'OWN', 1, 'An issue', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
		t.Fatalf("file an issue in the project this transaction made: %v", err)
	}
	policyIssueKeys(t, open, own, []string{"NEWER-1", "OLD-1", "OWN-1"})
	if err := own.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	prepare := func(project string, revision int, state string) {
		t.Helper()
		execFixture(t, ctx, system, state+" the privacy of "+project, fmt.Sprintf(`
			insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('%s', %d, '%s', 'alice@example.com', now())`, project, revision, state))
	}
	for _, step := range []struct {
		project  string
		revision int
		state    string
		every    bool
	}{
		{"OLD", 1, "preparing", false},
		{"OLD", 2, "cancelled", true},
		{"NEWER", 1, "preparing", false},
		{"OLD", 3, "cancelled", false},
		{"NEWER", 2, "cancelled", true},
		{"NEWER", 3, "committed", false},
		{"NEWER", 4, "cancelled", true},
	} {
		prepare(step.project, step.revision, step.state)
		wantOpen, wantUnknown := []string{"OLD-1"}, []string(nil)
		if step.every {
			wantOpen = []string{"NEWER-1", "OLD-1"}
			wantUnknown = wantOpen
		}
		policyIssueKeys(t, open, request, wantOpen)
		policyIssueKeys(t, unknown, request, wantUnknown)
		policyIssueKeys(t, limited, request, []string{"OLD-1"})
	}

	seed("SECRET", "private")
	policyIssueKeys(t, open, request, []string{"OLD-1"})
	policyIssueKeys(t, unknown, request, nil)
	policyIssueKeys(t, limited, request, []string{"OLD-1"})

	execFixture(t, ctx, system, "make the listed project the private one", `update projects set visibility = case key when 'OLD' then 'private' else 'public' end`)
	policyIssueKeys(t, open, request, []string{"OLD-1"})
	policyIssueKeys(t, unknown, request, nil)
}

func TestThePrivacyConditionSeesAPrivateProjectAPolicyHides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "hide private projects from requests", `
		alter table projects enable row level security;
		create policy public_projects on projects for select to dispatch_app using (visibility = 'public')`)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	open := WithViewer(ctx, Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true})
	require := func(security string, active bool) {
		t.Helper()
		execFixture(t, ctx, system, "run the condition as its "+security, `alter function public.dispatch_privacy_active() security `+security)
		var got, visible bool
		if err := request.QueryRow(open, `select public.dispatch_privacy_active(), exists (select from public.projects where visibility = 'private')`).Scan(&got, &visible); err != nil {
			t.Fatal(err)
		}
		if visible || got != active {
			t.Fatalf("as its %s, with the private project visible to the request %t, the condition answers %t, want it hidden and %t", security, visible, got, active)
		}
	}
	require("definer", true)
	policyIssueKeys(t, open, request, []string{"PUB-1"})
	require("invoker", false)
}

func TestTheIssuePolicyReadsTheViewersProjectsOnceAStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	execFixture(t, ctx, system, "seed many issues", `
		insert into projects (key, name, default_assignee) values ('MANY', 'Many', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
			select 'MANY-' || n, 'MANY', n, 'An issue', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from generate_series(1, 40) n`)
	read := func(projects string) (rows, calls int) {
		t.Helper()
		tx, err := system.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, statement := range []string{
			`alter policy issue_viewer on issues using (project_key = any(` + projects + `))`,
			`set local track_functions = 'all'`,
			`set local enable_indexscan = off`, `set local enable_indexonlyscan = off`, `set local enable_bitmapscan = off`,
			`select set_config('dispatch.viewer_sees', 'MANY', true), set_config('dispatch.viewer_open', 'true', true)`,
			`set local role ` + RequestRole,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := tx.QueryRow(ctx, `select count(*) from issues`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `reset role`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `select calls from pg_stat_xact_user_functions where funcname = 'dispatch_viewer_projects'`).Scan(&calls); err != nil {
			t.Fatal(err)
		}
		return rows, calls
	}
	if rows, calls := read(`(select dispatch_viewer_projects())::text[]`); rows != 40 || calls != 1 {
		t.Fatalf("the policy admitted %d rows over %d reads of the viewer's projects, want 40 over 1", rows, calls)
	}
	if rows, calls := read(`dispatch_viewer_projects()`); rows != 40 || calls < 40 {
		t.Fatalf("a policy with no scalar subquery admitted %d rows over %d reads, want 40 over at least 40: the count does not see a read for each row", rows, calls)
	}
}
