package store

import (
	"context"
	"errors"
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
		// issues_key_has_project_prefix judges the row before the policy does, so the key moves too.
		`update issues set key = 'PRIV-3', project_key = 'PRIV', number = 3 where key = 'PUB-1'`,
	} {
		if _, err := request.Exec(outsider, statement); !refusedByPolicy(err) {
			t.Fatalf("WITH CHECK allowed %s: %v", statement, err)
		}
		tx, err := request.Begin(member)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(member, statement)
		if refusedByPolicy(err) {
			t.Errorf("control, the policy refused %s to a viewer that sees both projects: %v", statement, err)
		}
		if err := tx.Rollback(member); err != nil {
			t.Fatal(err)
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

func TestIssuePolicyKeepsOwnerConnectedPreviousBuildWorking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	tx, err := system.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var maintenanceOwner string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&maintenanceOwner); err != nil {
		t.Fatal(err)
	}
	role := "previous_owner_" + randomDatabaseSuffix(t)
	for _, statement := range []string{`create role ` + role + ` nologin nosuperuser nobypassrls`, `grant usage, create on schema public to ` + role, `grant select, insert, update, delete on all tables in schema public to ` + role, `grant usage, select, update on all sequences in schema public to ` + role, `grant execute on function public.priority_members_recompute(text[],text,boolean), public.issue_resolved_recompute(text[],boolean) to ` + role, `grant ` + role + ` to current_user with set true, inherit false`, `alter table issues owner to ` + role, `set local role ` + role} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `grant select, insert, update, delete on issues to `+pgx.Identifier{maintenanceOwner}.Sanitize()); err != nil {
		t.Fatal(err)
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
			('PRIV-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"priority":1,"repo":"example/hidden-cut"}', false, '2026-12-25 10:00:00+00'),
			('PUB-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"PRIV-1"}', false, '2026-12-25 10:00:00+00'),
			('PRIV-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"priority":2,"repo":"example/hidden-after"}', false, '2026-12-25 12:00:00+00')`)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	outsider := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	var keys []string
	var ancestorPriority int16
	var ancestorRepo string
	if err := request.QueryRow(outsider, `
		select coalesce(array_agg(key order by depth), '{}'),
			max(priority) filter (where depth = 1), max(repo) filter (where depth = 1)
		from dispatch_issue_inheritance(array['PUB-1', 'PRIV-1'])`).Scan(&keys, &ancestorPriority, &ancestorRepo); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{"PUB-1", "PRIV-1"}) || ancestorPriority != 1 || ancestorRepo != "example/hidden" {
		t.Fatalf("present inheritance keys=%v priority=%d repo=%q", keys, ancestorPriority, ancestorRepo)
	}
	var hiddenOnly []string
	if err := request.QueryRow(outsider, `select coalesce(array_agg(key), '{}') from dispatch_issue_inheritance(array['PRIV-1'])`).Scan(&hiddenOnly); err != nil || len(hiddenOnly) != 0 {
		t.Fatalf("hidden subject returned %v: %v", hiddenOnly, err)
	}
	if err := request.QueryRow(outsider, `
		select max(priority) filter (where depth = 1), max(repo) filter (where depth = 1)
		from dispatch_issue_inheritance(array['PUB-1'], '2026-12-25 11:00:00+00'::timestamptz)`).Scan(&ancestorPriority, &ancestorRepo); err != nil || ancestorPriority != 1 || ancestorRepo != "example/hidden-cut" {
		t.Fatalf("cut inheritance priority=%d repo=%q: %v", ancestorPriority, ancestorRepo, err)
	}
	var ownerKeys []string
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(key order by depth), '{}') from dispatch_issue_inheritance(array['PRIV-1'])`).Scan(&ownerKeys); err != nil || !slices.Equal(ownerKeys, []string{"PRIV-1"}) {
		t.Fatalf("system pool seed keys=%v: %v", ownerKeys, err)
	}
}
