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

// openToEveryRole lists each owner-run function of schema public that PUBLIC may run. One belongs
// here only where it answers nothing but whether a row is a public project's.
var openToEveryRole = []string{}

func ownerRunFunctions(t *testing.T, q Queryer) (open, unpinned []string) {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select p.proname::text, has_function_privilege('public'::name, p.oid, 'EXECUTE'),
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false)
		from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prosecdef
			and not exists (select from pg_catalog.pg_depend d
				where d.classid = 'pg_catalog.pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		order by 1`)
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
		if public {
			open = append(open, name)
		}
		if !pinned {
			unpinned = append(unpinned, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return open, unpinned
}

func requireRequestOwnerFunctionBoundary(t *testing.T, system *Store) {
	t.Helper()
	ctx := t.Context()
	open, unpinned := ownerRunFunctions(t, system.Pool)
	if !slices.Equal(open, openToEveryRole) {
		t.Errorf("PUBLIC may run the owner-run functions %q, want %q: revoke EXECUTE from PUBLIC on each other one", open, openToEveryRole)
	}
	if len(unpinned) > 0 {
		t.Errorf("the owner-run functions %q do not set search_path to pg_catalog, public, pg_temp", unpinned)
	}
	probe, err := system.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	if _, err := probe.Exec(ctx, `create function public.probe_owner_run() returns boolean language sql security definer as $$ select true $$`); err != nil {
		t.Fatal(err)
	}
	if open, unpinned := ownerRunFunctions(t, probe); !slices.Contains(open, "probe_owner_run") || !slices.Contains(unpinned, "probe_owner_run") {
		t.Errorf("the test does not see an owner-run function it made: open %q, unpinned %q", open, unpinned)
	}
	if err := probe.Rollback(ctx); err != nil {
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
		{"public.dispatch_read_display_trees(integer,bytea[],smallint[])", true},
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
		`select * from public.dispatch_read_display_trees(1, array[decode('00','hex')], array[0::smallint])`,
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

// TestEveryViewReadsAsItsCaller: a view with no security_invoker reads its tables as its owner,
// past every policy, so each view of schema public sets it.
func TestEveryViewReadsAsItsCaller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	views := func() (asOwner []string, read int) {
		rows, err := system.Pool.Query(ctx, `
			select c.relname::text, coalesce(c.reloptions && array['security_invoker=on', 'security_invoker=true'], false)
			from pg_catalog.pg_class c
			where c.relnamespace = 'public'::regnamespace and c.relkind = 'v'
				and not exists (select from pg_catalog.pg_depend d
					where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
			order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var invoker bool
			if err := rows.Scan(&name, &invoker); err != nil {
				t.Fatal(err)
			}
			read++
			if !invoker {
				asOwner = append(asOwner, name)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return asOwner, read
	}
	asOwner, read := views()
	if at := slices.Index(asOwner, "events_reader"); at >= 0 {
		expected, err := canonicalRowSecurityCatalog()
		if err != nil {
			t.Fatal(err)
		}
		if err := checkReaderMask(ctx, system.Pool, expected.Relations["events_reader"]); err != nil {
			t.Fatal(err)
		}
		asOwner = slices.Delete(asOwner, at, at+1)
	}
	if len(asOwner) > 0 || read == 0 {
		t.Errorf("%d views were read, and %q read their tables as the owner: set security_invoker on each, also on one that a migration replaces", read, asOwner)
	}
	if _, err := system.Pool.Exec(ctx, `create view probe_view as select 1 as one`); err != nil {
		t.Fatal(err)
	}
	if asOwner, _ := views(); !slices.Contains(asOwner, "probe_view") {
		t.Errorf("the test does not see a view it made: %q", asOwner)
	}
}

func TestTheRolesHoldWhatTheMigrationGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	if _, err := system.Pool.Exec(ctx, `create table later_probe (id bigserial primary key)`); err != nil {
		t.Fatal(err)
	}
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
							when 'key_fill_control' then false
							when 'pull_request_item_claim_marks' then false
							when 'question_document_removals' then p.privilege = 'SELECT'
							when 'search_term_queue_sources' then false
							when 'session_history_complete' then false
							when 'session_tuple_marks' then false
							when 'text_trees_legacy' then false
							else true
						end
				union all
				select c.relname::text || '/USAGE'
				from pg_catalog.pg_class c
				where c.relnamespace = 'public'::regnamespace and c.relkind = 'S'
					and not exists (select from pg_catalog.pg_depend d
						where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
					and case when c.relkind = 'S' then has_sequence_privilege($1, c.oid, 'USAGE') is not distinct from
						(c.relname = 'pull_request_item_claim_marks_id_seq') else false end
			) grants`, RequestRole).Scan(&mismatched); err != nil {
			t.Fatal(err)
		}
		return mismatched
	}
	if got := mismatches(); len(got) > 0 {
		t.Errorf("%s privileges differ from the producers' contract: %q", RequestRole, got)
	}
	if _, err := system.Pool.Exec(ctx, `revoke insert on later_probe from dispatch_app;
		grant select on key_fill_control to dispatch_app;
		grant insert on question_document_removals to dispatch_app;
		grant select on search_term_queue_sources to dispatch_app;
		grant select on session_history_complete to dispatch_app;
		grant select on session_tuple_marks to dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if got, want := mismatches(), []string{"key_fill_control/SELECT", "later_probe/INSERT", "question_document_removals/INSERT", "search_term_queue_sources/SELECT", "session_history_complete/SELECT", "session_tuple_marks/SELECT"}; !slices.Equal(got, want) {
		t.Errorf("missing and excessive privilege controls = %q, want %q", got, want)
	}
	var creates bool
	if err := system.Pool.QueryRow(ctx, `select has_schema_privilege($1, 'public', 'CREATE') or has_schema_privilege($2, 'public', 'CREATE')`,
		RequestRole, LimitedReaderRole).Scan(&creates); err != nil {
		t.Fatal(err)
	}
	if creates {
		t.Error("a request role may create an object in schema public, where an owner-run function would find it")
	}
	var held int
	if err := system.Pool.QueryRow(ctx, `
		select count(*) from pg_catalog.pg_shdepend d join pg_catalog.pg_roles r on r.oid = d.refobjid
		where r.rolname = $1 and d.refclassid = 'pg_catalog.pg_authid'::regclass and d.deptype in ('a', 'o')`, LimitedReaderRole).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Errorf("%s holds %d privileges or objects, and the read-only login inherits each", LimitedReaderRole, held)
	}
}

// TestTheRequestRolesApplyAsALoginThatMakesNoRole: a login without CREATEROLE applies the
// migration once an administrator has made both roles and granted dispatch_app to it.
func TestTheRequestRolesApplyAsALoginThatMakesNoRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openEmptyTestStore(t)
	text, err := migrationFiles.ReadFile("migrations/20261225163000_request_roles.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := system.Pool.Exec(ctx, string(text)); err != nil {
		t.Fatalf("make the roles as the test's login: %v", err)
	}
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
	database := pgx.Identifier{conn.Config().Database}.Sanitize()
	for _, statement := range []string{
		`create role ` + login + ` nologin nocreaterole`,
		`grant dispatch_app to ` + login + ` with set true, inherit false`,
		`grant ` + login + ` to current_user with set true, inherit true`,
		`alter database ` + database + ` owner to ` + login,
		`set local role ` + login,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			var refused *pgconn.PgError
			if errors.As(err, &refused) && refused.Code == "42501" {
				testdb.SkipOutsideCI(t, "the test server's login may not run %q: %v", statement, err)
			}
			t.Fatalf("%s: %v", statement, err)
		}
	}
	control, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(ctx, `create role `+login+`_made`); err == nil {
		t.Error("the login makes roles, so the run below proves nothing")
	}
	if err := control.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, strings.TrimSpace(string(text))); err != nil {
		t.Errorf("apply the migration as a login without CREATEROLE: %v", err)
	}
}
