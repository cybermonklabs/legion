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

func requireRequestOwnerFunctionBoundary(t *testing.T, system *Store) {
	t.Helper()
	ctx := t.Context()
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
	rows.Close()
	for _, signature := range []string{"public.priority_members_recompute(text[],text,boolean)", "public.issue_resolved_recompute(text[],boolean)", "public.dispatch_issue_inheritance(text[],timestamptz)", "public.dispatch_read_display_trees(integer,bytea[],smallint[])"} {
		var public, reader, request bool
		if err := system.Pool.QueryRow(ctx, `select has_function_privilege('public'::name, $1::regprocedure, 'EXECUTE'), has_function_privilege($2::name, $1::regprocedure, 'EXECUTE'), has_function_privilege($3::name, $1::regprocedure, 'EXECUTE')`, signature, LimitedReaderRole, RequestRole).Scan(&public, &reader, &request); err != nil {
			t.Fatal(err)
		}
		if public || reader || !request {
			t.Fatalf("%s execute public=%t reader=%t request=%t", signature, public, reader, request)
		}
	}
	for _, statement := range []string{
		`select public.priority_members_recompute(array['NONE-1'], null, false)`,
		`select public.issue_resolved_recompute(array['NONE-1'], false)`,
		`select * from public.dispatch_issue_inheritance(array['NONE-1'])`,
		`select * from public.dispatch_read_display_trees(1, array[decode('00','hex')], array[0::smallint])`,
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
	maskFound := false
	for rows.Next() {
		var name string
		var invoker bool
		if err := rows.Scan(&name, &invoker); err != nil {
			t.Fatal(err)
		}
		count++
		if name == "events_reader" {
			maskFound = true
			continue
		}
		if !invoker {
			t.Errorf("view %s bypasses its caller's policies", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if maskFound {
		expected, err := canonicalRowSecurityCatalog()
		if err != nil {
			t.Fatal(err)
		}
		if err := checkReaderMask(t.Context(), system.Pool, expected.Relations["events_reader"]); err != nil {
			t.Fatal(err)
		}
	}
	if count == 0 {
		t.Fatal("no view was checked")
	}
}

func TestTheRolesHoldWhatTheMigrationGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	execFixture(t, ctx, system, "make later table", `create table later_probe (id bigserial primary key)`)
	mismatches := func() []string {
		t.Helper()
		var mismatched []string
		if err := system.Pool.QueryRow(ctx, `
			select coalesce(array_agg(name order by name), '{}') from (
				select c.relname::text || '/' || p.privilege as name
				from pg_catalog.pg_class c
				cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE']) p(privilege)
				where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v')
					and not exists (select from pg_catalog.pg_depend d
						where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
					and has_table_privilege($1, c.oid, p.privilege) is distinct from
						case c.relname
							when 'question_document_removals' then p.privilege = 'SELECT'
							when 'search_term_queue_sources' then false
							else true
						end
				union all
				select c.relname::text || '/USAGE'
				from pg_catalog.pg_class c
				where c.relnamespace = 'public'::regnamespace and c.relkind = 'S'
					and not exists (select from pg_catalog.pg_depend d
						where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
					and case when c.relkind = 'S' then not has_sequence_privilege($1, c.oid, 'USAGE') else false end
			) grants`, RequestRole).Scan(&mismatched); err != nil {
			t.Fatal(err)
		}
		return mismatched
	}
	if got := mismatches(); len(got) > 0 {
		t.Errorf("%s privileges differ from the producers' contract: %q", RequestRole, got)
	}
	if _, err := system.Pool.Exec(ctx, `revoke insert on later_probe from dispatch_app;
		grant insert on question_document_removals to dispatch_app;
		grant select on search_term_queue_sources to dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if got, want := mismatches(), []string{"later_probe/INSERT", "question_document_removals/INSERT", "search_term_queue_sources/SELECT"}; !slices.Equal(got, want) {
		t.Errorf("missing and excessive privilege controls = %q, want %q", got, want)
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
