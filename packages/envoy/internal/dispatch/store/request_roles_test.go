package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestNoOwnerRunFunctionIsOpenToTheReadLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	rows, err := system.Pool.Query(ctx, `select p.proname::text, has_function_privilege('public'::name, p.oid, 'EXECUTE'), coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false) from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace and p.prosecdef and not exists (select from pg_catalog.pg_depend d where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var public, pinned bool
		if err := rows.Scan(&name, &public, &pinned); err != nil {
			t.Fatal(err)
		}
		if public || !pinned {
			t.Errorf("owner function %s public=%t pinned=%t", name, public, pinned)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, function := range []struct {
		signature string
		request   bool
	}{
		{"public.priority_members_recompute(text[],text,boolean)", true},
		{"public.issue_resolved_recompute(text[],boolean)", true},
		{"public.dispatch_issue_inheritance(text[],timestamptz)", false},
		{"public.dispatch_issue_inherited_values(text[],timestamptz)", true},
		{"public.dispatch_issue_search_keys(tsquery,text,bigint)", true},
		{"public.dispatch_privacy_active()", true},
		{"public.dispatch_viewer_projects()", true},
	} {
		var public, reader, request bool
		if err := system.Pool.QueryRow(ctx, `select has_function_privilege('public'::name, $1::regprocedure, 'EXECUTE'), has_function_privilege($2::name, $1::regprocedure, 'EXECUTE'), has_function_privilege($3::name, $1::regprocedure, 'EXECUTE')`, function.signature, LimitedReaderRole, RequestRole).Scan(&public, &reader, &request); err != nil {
			t.Fatal(err)
		}
		if public || reader || request != function.request {
			t.Fatalf("%s execute public=%t reader=%t request=%t, want request=%t", function.signature, public, reader, request, function.request)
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
		login := "rls_reader_" + randomDatabaseSuffix(t)
		for _, step := range []string{
			`create role ` + login + ` nologin nosuperuser nobypassrls`,
			`grant ` + LimitedReaderRole + ` to ` + login,
			`grant usage on schema public to ` + login,
			`grant ` + login + ` to current_user with set true, inherit false`,
			`set local role ` + login,
		} {
			if _, err := tx.Exec(ctx, step); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}
		}
		_, denied := tx.Exec(ctx, statement)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if !refusedByPolicy(denied) {
			t.Fatalf("read login ran %s: %v", statement, denied)
		}
	}
}

func TestEveryViewReadsAsItsCaller(t *testing.T) {
	t.Parallel()
	system := openTestStore(t)
	rows, err := system.Pool.Query(context.Background(), `select c.relname::text, coalesce(c.reloptions && array['security_invoker=on', 'security_invoker=true'], false) from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'v' and not exists (select from pg_catalog.pg_depend d where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var name string
		var invoker bool
		if err := rows.Scan(&name, &invoker); err != nil {
			t.Fatal(err)
		}
		count++
		if !invoker {
			t.Errorf("view %s bypasses its caller's policies", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("no view was checked")
	}
}

func TestTheReadRoleReadsEveryIssueAndEveryViewBesideThePolicy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	tx := readerTx(t, system)
	role := readerProbeRole(t, tx)
	rows, err := tx.Query(ctx, `
		select c.relname::text, string_agg(quote_ident(a.attname), ', ' order by a.attnum) filter (where has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT'))
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'v'
		  and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		group by c.relname order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	type view struct {
		Name    string
		Columns *string
	}
	views, err := pgx.CollectRows(rows, pgx.RowToStructByPos[view])
	if err != nil {
		t.Fatal(err)
	}
	if len(views) == 0 {
		t.Fatal("no view was read")
	}
	for _, read := range views {
		if read.Columns == nil {
			t.Errorf("the read role reads no column of the view %s", read.Name)
			continue
		}
		if err := readAs(t, tx, role, "select "+*read.Columns+" from public."+pgx.Identifier{read.Name}.Sanitize()); err != nil {
			t.Errorf("read the view %s as a member of the read role: %v", read.Name, err)
		}
	}
	readerSQL(t, tx, "set local role "+role)
	policyIssueKeys(t, ctx, tx, []string{"PRIV-1", "PUB-1"})
}

func TestTheRolesHoldWhatTheMigrationGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	execFixture(t, ctx, system, "make later table", `create table later_probe (id bigserial primary key)`)
	var without []string
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text order by c.relname), '{}') from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and not exists (select from pg_catalog.pg_depend d where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e') and case when c.relkind in ('r', 'p', 'v') then not (has_table_privilege($1, c.oid, 'SELECT') and has_table_privilege($1, c.oid, 'INSERT') and has_table_privilege($1, c.oid, 'UPDATE') and has_table_privilege($1, c.oid, 'DELETE')) when c.relkind = 'S' then not has_sequence_privilege($1, c.oid, 'USAGE') else false end`, RequestRole).Scan(&without); err != nil {
		t.Fatal(err)
	}
	closed := []string{"landed_commits", "pull_request_item_claim_marks", "pull_request_item_heads", "pull_request_items", "question_document_removals", "session_history_complete", "session_tuple_marks"}
	readOnly := []string{"workflow_step_counts", "workflow_step_groups", "workflow_step_order"}
	if want := slices.Concat(closed, readOnly); !slices.Equal(without, want) {
		t.Fatalf("request role lacks a table or sequence privilege on %v, want %v, which only functions of the owner write", without, want)
	}
	var opened []string
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(name order by name), '{}') from unnest($2::text[]) name
		where has_table_privilege($1, 'public.' || name, 'SELECT, INSERT, UPDATE, DELETE')`, RequestRole, closed).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if len(opened) > 0 {
		t.Fatalf("request role holds a privilege on %v, want none", opened)
	}
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(name order by name), '{}') from unnest($2::text[]) name
		where has_table_privilege($1, 'public.' || name, 'SELECT') and not has_table_privilege($1, 'public.' || name, 'INSERT, UPDATE, DELETE')`, RequestRole, readOnly).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(opened, readOnly) {
		t.Fatalf("request role reads and does not write %v, want %v", opened, readOnly)
	}
	var creates bool
	if err := system.Pool.QueryRow(ctx, `select has_schema_privilege($1, 'public', 'CREATE') or has_schema_privilege($2, 'public', 'CREATE')`, RequestRole, LimitedReaderRole).Scan(&creates); err != nil {
		t.Fatal(err)
	}
	if creates {
		t.Fatal("request or reader role can create schema objects")
	}
	var held []string
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(d.deptype::text order by d.deptype), '{}') from pg_catalog.pg_shdepend d join pg_catalog.pg_roles r on r.oid = d.refobjid where r.rolname = $1 and d.refclassid = 'pg_catalog.pg_authid'::regclass and d.deptype in ('a', 'o')`, LimitedReaderRole).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held, []string{}) {
		t.Fatalf("reader role holds privileges or objects: %v", held)
	}
}

func TestTheRequestRolesApplyAsALoginThatMakesNoRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openEmptyTestStore(t)
	text, err := migrationFiles.ReadFile("migrations/20261225163000_request_roles.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, system, "bootstrap roles", string(text))
	conn, err := pgx.ConnectConfig(ctx, system.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	login := "rls_no_createrole_" + randomDatabaseSuffix(t)
	for _, statement := range []string{`create role ` + login + ` nologin nocreaterole`, `grant dispatch_app to ` + login + ` with set true, inherit false`, `grant ` + login + ` to current_user with set true, inherit true`, `alter database ` + pgx.Identifier{conn.Config().Database}.Sanitize() + ` owner to ` + login, `set local role ` + login} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			var refused *pgconn.PgError
			if errors.As(err, &refused) && refused.Code == "42501" {
				testdb.SkipOutsideCI(t, "cannot create test login: %v", err)
			}
			t.Fatal(err)
		}
	}
	control, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(ctx, `create role `+login+`_made`); err == nil {
		t.Error("control login can create roles")
	}
	if err := control.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, strings.TrimSpace(string(text))); err != nil {
		t.Fatal(err)
	}
}

func TestTheViewerFunctionsReadTheViewerAndFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	const read = `select to_jsonb(r)::text from (select dispatch_viewer_projects() as projects, dispatch_viewer_open() as open, dispatch_viewer_person() as person, dispatch_viewer_session() as session, dispatch_viewer_project() as project, dispatch_viewer_parties() as parties, dispatch_request_role() as request) r`
	const closed = `{"open": false, "person": null, "parties": [], "project": null, "request": true, "session": null, "projects": []}`
	for i := range 2 {
		var got string
		if err := request.pool.QueryRow(ctx, read).Scan(&got); err != nil || got != closed {
			t.Fatalf("unset settings=%s: %v", got, err)
		}
		if i == 0 {
			viewed := WithViewer(ctx, Viewer{Sees: []string{"A", "B"}, Person: "person@example.com", Session: "s", HeldTo: "B", Open: true})
			const want = `{"open": true, "person": "person@example.com", "parties": ["person:person@example.com"], "project": "B", "request": true, "session": "s", "projects": ["A", "B"]}`
			if err := request.QueryRow(viewed, read).Scan(&got); err != nil || got != want {
				t.Fatalf("viewer settings=%s: %v", got, err)
			}
		}
	}
}
